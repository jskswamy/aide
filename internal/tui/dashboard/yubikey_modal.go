package dashboard

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

var errCommitCancelled = errors.New("commit cancelled by user")

const (
	defaultTouchWaitMsg = yubikey.DefaultTouchWaitMsg
	commitDrainTimeout  = yubikey.DefaultDrainTimeout
)

type commitPromptKind = yubikey.PromptKind

const (
	commitPromptNone         commitPromptKind = yubikey.PromptNone
	commitPromptRequestValue commitPromptKind = yubikey.PromptRequestValue
	commitPromptConfirm      commitPromptKind = yubikey.PromptConfirm
)

type commitPrompt struct {
	kind       commitPromptKind
	pluginName string
	prompt     string
	secret     bool
	yes        string
	no         string
}

func (p commitPrompt) toYK() yubikey.Prompt {
	return yubikey.Prompt{
		Kind:       p.kind,
		PluginName: p.pluginName,
		Prompt:     p.prompt,
		Secret:     p.secret,
		Yes:        p.yes,
		No:         p.no,
	}
}

func fromYKPrompt(p yubikey.Prompt) commitPrompt {
	return commitPrompt{
		kind:       p.Kind,
		pluginName: p.PluginName,
		prompt:     p.Prompt,
		secret:     p.Secret,
		yes:        p.Yes,
		no:         p.No,
	}
}

type commitReply struct {
	value    string
	choseYes bool
	err      error
}

type commitEvent struct {
	pluginName  string
	message     string
	isWaitTimer bool
}

func (e commitEvent) toYK() yubikey.Event {
	return yubikey.Event{
		PluginName:  e.pluginName,
		Message:     e.message,
		IsWaitTimer: e.isWaitTimer,
	}
}

type commitResult struct {
	conflict      bool
	conflictMsg   string
	conflictFiles []string
	err           error
	rollbackErr   error
}

type commitPromptMsg struct {
	sess   *commitSession
	prompt commitPrompt
}

type commitEventMsg struct {
	sess  *commitSession
	event commitEvent
}

type commitDoneMsg struct {
	sess   *commitSession
	result commitResult
}

type commitSessionParams struct {
	stage              *configStage
	configDir          string
	configPath         string
	homeDir            string
	forceOverwrite     bool
	afterAction        reviewAfterAction
	prepareFn          func(storePath string, kv map[string][]byte, recipients []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error)
	discoverRecipients func() ([]secrets.AgeRecipient, error)
}

// commitSession coordinates an asynchronous Two-Phase Commit goroutine with
// the BubbleTea UI over typed channels. It owns deep copies of commitCfg and
// commitSecrets and zeroes commitSecrets before exiting, sharing zero mutable
// memory with the UI model.
type commitSession struct {
	promptCh   chan commitPrompt
	eventCh    chan commitEvent // buffered, NEVER closed; only doneCh is closed
	replyCh    chan commitReply
	cancelCh   chan struct{}
	cancelOnce sync.Once
	doneCh     chan struct{}
	resultCh   chan commitResult

	commitCfg            *config.Config
	commitSecrets        map[SecretKey][]byte
	baselineFingerprints map[string][32]byte
	configDir            string
	configPath           string
	homeDir              string
	forceOverwrite       bool
	afterAction          reviewAfterAction
	prepareFn            func(storePath string, kv map[string][]byte, recipients []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error)
	discoverRecipients   func() ([]secrets.AgeRecipient, error)
}

func startCommitSession(p commitSessionParams) *commitSession {
	s := &commitSession{
		promptCh:             make(chan commitPrompt),
		eventCh:              make(chan commitEvent, 16),
		replyCh:              make(chan commitReply),
		cancelCh:             make(chan struct{}),
		doneCh:               make(chan struct{}),
		resultCh:             make(chan commitResult, 1),
		commitCfg:            p.stage.Draft().Clone(),
		commitSecrets:        p.stage.ClonePendingSecrets(),
		baselineFingerprints: p.stage.Fingerprints(),
		configDir:            p.configDir,
		configPath:           p.configPath,
		homeDir:              p.homeDir,
		forceOverwrite:       p.forceOverwrite,
		afterAction:          p.afterAction,
		prepareFn:            p.prepareFn,
		discoverRecipients:   p.discoverRecipients,
	}
	go s.run()
	return s
}

// Cancel signals cancellation via sync.Once so repeated Ctrl+C presses are safe.
func (s *commitSession) Cancel() {
	if s == nil {
		return
	}
	s.cancelOnce.Do(func() {
		close(s.cancelCh)
	})
}

// WaitDrain waits briefly for the commit goroutine (including any in-flight
// Phase 2 atomic flush or LIFO rollback) to finish before exiting.
func (s *commitSession) WaitDrain(timeout time.Duration) {
	if s == nil {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.doneCh:
	case <-timer.C:
	}
}

func (s *commitSession) sendReply(r commitReply) {
	if s == nil {
		return
	}
	select {
	case s.replyCh <- r:
	case <-s.cancelCh:
	case <-s.doneCh:
	}
}

func (s *commitSession) zeroCommitSecrets() {
	for _, v := range s.commitSecrets {
		clear(v)
	}
	clear(s.commitSecrets)
}

func (s *commitSession) clientUI() *plugin.ClientUI {
	return yubikey.NewPluginClientUI(
		func(p yubikey.Prompt) (yubikey.Reply, error) {
			select {
			case s.promptCh <- fromYKPrompt(p):
			case <-s.cancelCh:
				return yubikey.Reply{}, errCommitCancelled
			}
			select {
			case r := <-s.replyCh:
				return yubikey.Reply{Value: r.value, ChoseYes: r.choseYes, Err: r.err}, nil
			case <-s.cancelCh:
				return yubikey.Reply{}, errCommitCancelled
			}
		},
		func(ev yubikey.Event) {
			select {
			case s.eventCh <- commitEvent{
				pluginName:  ev.PluginName,
				message:     ev.Message,
				isWaitTimer: ev.IsWaitTimer,
			}:
			case <-s.doneCh:
			default:
			}
		},
		s.cancelCh,
		errCommitCancelled,
	)
}

func (s *commitSession) run() {
	res := s.execute()
	s.zeroCommitSecrets()
	close(s.doneCh)
	s.resultCh <- res
}

type preparedSecretStore struct {
	storeName   string
	storePath   string
	data        []byte
	preReadHash [32]byte
	existed     bool
}

func (s *commitSession) execute() commitResult {
	// Phase 1: Interactive in-memory secret preparation (zero disk writes).
	byStore := make(map[string]map[string][]byte)
	for sk, val := range s.commitSecrets {
		if byStore[sk.Store] == nil {
			byStore[sk.Store] = make(map[string][]byte)
		}
		byStore[sk.Store][sk.Key] = val
	}
	storeNames := slices.Sorted(maps.Keys(byStore))

	var (
		prepared         []preparedSecretStore
		recipients       []string
		recipientsLoaded bool
	)
	ui := s.clientUI()

	for _, storeName := range storeNames {
		if s.isCancelled() {
			return commitResult{err: errCommitCancelled}
		}

		storePath, pathErr := safeSecretStorePath(s.configDir, storeName)
		if pathErr != nil {
			return commitResult{err: pathErr}
		}
		var storeRecips []string
		if _, statErr := os.Stat(storePath); errors.Is(statErr, os.ErrNotExist) {
			if !recipientsLoaded {
				discoverFn := s.discoverRecipients
				if discoverFn == nil {
					discoverFn = secrets.DiscoverRecipients
				}
				recs, rerr := discoverFn()
				if rerr != nil {
					return commitResult{err: fmt.Errorf("discovering age recipients for secrets/%s.enc.yaml: %w", storeName, rerr)}
				}
				if len(recs) != 1 {
					return commitResult{err: fmt.Errorf("new store secrets/%s.enc.yaml requires exactly 1 age recipient (found %d)", storeName, len(recs))}
				}
				recipients = []string{recs[0].PublicKey}
				recipientsLoaded = true
			}
			storeRecips = recipients
		}

		prepFn := s.prepareFn
		if prepFn == nil {
			prepFn = secrets.PrepareKeysWithUI
		}
		data, preHash, existed, err := prepFn(storePath, byStore[storeName], storeRecips, ui)
		if err != nil {
			if errors.Is(err, errCommitCancelled) || s.isCancelled() {
				return commitResult{err: errCommitCancelled}
			}
			return commitResult{err: fmt.Errorf("preparing secrets/%s.enc.yaml: %w", storeName, err)}
		}
		prepared = append(prepared, preparedSecretStore{
			storeName:   storeName,
			storePath:   storePath,
			data:        data,
			preReadHash: preHash,
			existed:     existed,
		})
	}

	if s.isCancelled() {
		return commitResult{err: errCommitCancelled}
	}

	// Phase 2: Fast non-interactive conflict check, atomic flush & LIFO rollback.
	if !s.forceOverwrite {
		currentFP := SnapshotConfigFingerprints(s.configDir)
		if !maps.Equal(s.baselineFingerprints, currentFP) {
			changed := diffFingerprintKeys(s.baselineFingerprints, currentFP)
			return commitResult{
				conflict:      true,
				conflictMsg:   "Configuration files changed on disk since loaded",
				conflictFiles: changed,
			}
		}
	}

	type storeSnapshot struct {
		prevBytes []byte
		prevMode  os.FileMode
		hadPrev   bool
	}
	snapshots := make([]storeSnapshot, len(prepared))
	for i, ps := range prepared {
		verifiedPath, pathErr := safeSecretStorePath(s.configDir, ps.storeName)
		if pathErr != nil {
			return commitResult{err: pathErr}
		}
		ps.storePath = verifiedPath
		prepared[i] = ps

		rel := "secrets/" + ps.storeName + ".enc.yaml"
		info, lstatErr := os.Lstat(ps.storePath)
		switch {
		case lstatErr == nil:
			if info.Mode()&os.ModeSymlink != 0 {
				return commitResult{err: fmt.Errorf("refusing to write symlinked secret store %s", rel)}
			}
			if !info.Mode().IsRegular() {
				return commitResult{err: fmt.Errorf("refusing to write non-regular secret store %s", rel)}
			}
			if !ps.existed {
				return commitResult{
					conflict:      true,
					conflictMsg:   "Encrypted secret store was created on disk during commit",
					conflictFiles: []string{rel},
				}
			}
			curBytes, readErr := os.ReadFile(ps.storePath) // #nosec G304 -- validated via safeSecretStorePath and Lstat
			if readErr != nil || sha256.Sum256(curBytes) != ps.preReadHash {
				return commitResult{
					conflict:      true,
					conflictMsg:   "Encrypted secret store changed on disk during commit",
					conflictFiles: []string{rel},
				}
			}
			snapshots[i] = storeSnapshot{
				prevBytes: curBytes,
				prevMode:  info.Mode().Perm(),
				hadPrev:   true,
			}
		case errors.Is(lstatErr, os.ErrNotExist):
			if ps.existed {
				return commitResult{
					conflict:      true,
					conflictMsg:   "Encrypted secret store changed on disk during commit",
					conflictFiles: []string{rel},
				}
			}
		default:
			return commitResult{err: fmt.Errorf("statting %s: %w", rel, lstatErr)}
		}
	}

	var rollbacks []func() error
	runRollback := func() error {
		var errs []error
		for i := len(rollbacks) - 1; i >= 0; i-- {
			if rerr := rollbacks[i](); rerr != nil {
				errs = append(errs, rerr)
			}
		}
		return errors.Join(errs...)
	}

	if len(prepared) > 0 {
		secretsDir := filepath.Join(s.configDir, "secrets")
		if err := os.MkdirAll(secretsDir, 0o700); err != nil {
			return commitResult{err: fmt.Errorf("creating secrets directory: %w", err)}
		}
	}

	for i, ps := range prepared {
		if err := fsutil.AtomicWriteNoFollow(ps.storePath, ps.data); err != nil {
			rbErr := runRollback()
			return commitResult{
				err:         fmt.Errorf("writing secrets/%s.enc.yaml: %w", ps.storeName, err),
				rollbackErr: rbErr,
			}
		}

		pPath := ps.storePath
		snap := snapshots[i]
		if snap.hadPrev {
			prevBytes := snap.prevBytes
			prevMode := snap.prevMode
			rollbacks = append(rollbacks, func() error {
				if werr := fsutil.AtomicWriteNoFollow(pPath, prevBytes); werr != nil {
					return werr
				}
				if prevMode != 0 && prevMode != 0o600 {
					if cerr := os.Chmod(pPath, prevMode); cerr != nil {
						return cerr
					}
				}
				return nil
			})
		} else {
			rollbacks = append(rollbacks, func() error {
				err := os.Remove(pPath)
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			})
		}
	}

	restoreCfg, err := config.WriteConfigWithRollback(s.commitCfg, s.configPath, s.homeDir)
	if err != nil {
		rbErr := runRollback()
		return commitResult{
			err:         fmt.Errorf("writing configuration: %w", err),
			rollbackErr: rbErr,
		}
	}
	if restoreCfg != nil {
		rollbacks = append(rollbacks, restoreCfg)
	}

	return commitResult{}
}

func (s *commitSession) isCancelled() bool {
	select {
	case <-s.cancelCh:
		return true
	default:
		return false
	}
}

func diffFingerprintKeys(base, cur map[string][32]byte) []string {
	seen := make(map[string]bool, len(base)+len(cur))
	for k := range base {
		seen[k] = true
	}
	for k := range cur {
		seen[k] = true
	}
	var changed []string
	for _, k := range slices.Sorted(maps.Keys(seen)) {
		bv, inBase := base[k]
		cv, inCur := cur[k]
		if !inBase || !inCur || bv != cv {
			changed = append(changed, k)
		}
	}
	return changed
}

func waitCommitCmd(sess *commitSession) tea.Cmd {
	if sess == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case p := <-sess.promptCh:
			return commitPromptMsg{sess: sess, prompt: p}
		case ev := <-sess.eventCh:
			return commitEventMsg{sess: sess, event: ev}
		case res := <-sess.resultCh:
			return commitDoneMsg{sess: sess, result: res}
		}
	}
}

// yubikeyModal wraps shared yubikey.Modal for the Review & Save commit flow
// while preserving package-internal test inspection fields (prompt, kvInput).
type yubikeyModal struct {
	inner   yubikey.Modal
	prompt  commitPrompt
	kvInput tui.KeyValueInput
}

func newYubiKeyModal(theme tui.Theme) yubikeyModal {
	inner := yubikey.NewModal(theme, "Saving Configuration", "Saving configuration...")
	m := yubikeyModal{inner: inner}
	m.syncFromInner()
	return m
}

func (m *yubikeyModal) syncFromInner() {
	m.prompt = fromYKPrompt(m.inner.Prompt())
	m.kvInput = m.inner.KVInput()
}

func (m *yubikeyModal) Reset() {
	m.inner.Reset()
	m.syncFromInner()
}

func (m *yubikeyModal) SetSize(w, h int) {
	m.inner.SetSize(w, h)
	m.syncFromInner()
}

func (m *yubikeyModal) HandleEvent(ev commitEvent) {
	m.inner.HandleEvent(ev.toYK())
	m.syncFromInner()
}

func (m *yubikeyModal) HandlePrompt(p commitPrompt) tea.Cmd {
	cmd := m.inner.HandlePrompt(p.toYK())
	m.syncFromInner()
	return cmd
}

// Update handles keyboard input while a commit / YubiKey prompt is active.
func (m yubikeyModal) Update(msg tea.Msg, sess *commitSession) (yubikeyModal, tea.Cmd) {
	var cmd tea.Cmd
	m.inner, cmd = m.inner.UpdateWithHandlers(
		msg,
		func() { sess.Cancel() },
		func(r yubikey.Reply) {
			repErr := r.Err
			if errors.Is(repErr, yubikey.ErrCancelled) {
				repErr = errCommitCancelled
			}
			sess.sendReply(commitReply{
				value:    r.Value,
				choseYes: r.ChoseYes,
				err:      repErr,
			})
		},
	)
	m.syncFromInner()
	return m, cmd
}

// View renders the centered YubiKey / Saving modal box sized for termW x termH.
func (m yubikeyModal) View(termW, termH int) string {
	return m.inner.View(termW, termH)
}
