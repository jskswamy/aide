package conversation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	jsonlHeadScanBytes     = 8 << 20   // 8 MiB forward head pass for List
	jsonlTailScanBytes     = 32 << 20  // 32 MiB backward tail pass for List
	jsonlTitleGapScanBytes = 32 << 20  // 32 MiB ceiling for Phase 2 title gap sweep
	jsonlMaxTailSeek       = 256 << 20 // 256 MiB ceiling for ReadTurns forward tail-seek
	jsonlChunkBytes        = 64 << 10  // 64 KiB read/drain slice size
)

var (
	errInvalidRootPath = errors.New("conversation: store root must be a clean absolute path")
	errSymlinkOrNonDir = errors.New("conversation: store root must be a non-symlink directory")
	errNonRegularFile  = errors.New("conversation: path is not a regular file")
	errInvalidRelPath  = errors.New("conversation: invalid relative path")
)

// openStoreRoot verifies rootDir is a clean absolute path pointing to a
// non-symlink directory before opening it via os.OpenRoot. Missing roots
// return os.ErrNotExist so callers can treat uninitialized stores silently.
func openStoreRoot(rootDir string) (*os.Root, error) {
	if rootDir == "" || !filepath.IsAbs(rootDir) || filepath.Clean(rootDir) != rootDir {
		return nil, fmt.Errorf("%w: %q", errInvalidRootPath, rootDir)
	}
	info, err := os.Lstat(rootDir)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsDir() {
		return nil, fmt.Errorf("%w: %q", errSymlinkOrNonDir, rootDir)
	}
	return os.OpenRoot(rootDir)
}

// openRegularInRoot opens relPath inside root with O_RDONLY|O_NONBLOCK|O_NOFOLLOW
// and verifies f.Stat().Mode().IsRegular() so symlinks and FIFOs cannot escape
// or block callers.
func openRegularInRoot(root *os.Root, relPath string) (*os.File, os.FileInfo, error) {
	cleanRel, err := validateRelPath(relPath)
	if err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(cleanRel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w: %q", errNonRegularFile, cleanRel)
	}
	return f, info, nil
}

func validateRelPath(relPath string) (string, error) {
	if relPath == "" || filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, "\\") {
		return "", fmt.Errorf("%w: %q", errInvalidRelPath, relPath)
	}
	clean := filepath.Clean(relPath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || strings.ContainsRune(clean, 0) {
		return "", fmt.Errorf("%w: %q", errInvalidRelPath, relPath)
	}
	return clean, nil
}

// peekRecordKind scans only depth-1 JSON object keys with zero heap allocations
// and returns the raw (unquoted) byte slice of the top-level "type" string value.
// Nested "type" keys inside child objects or arrays are strictly ignored.
func peekRecordKind(line []byte) ([]byte, bool) {
	i := skipJSONWS(line, 0)
	if i >= len(line) || line[i] != '{' {
		return nil, false
	}
	i = skipJSONWS(line, i+1)
	if i >= len(line) || line[i] == '}' {
		return nil, false
	}
	for i < len(line) {
		if line[i] != '"' {
			return nil, false
		}
		key, next, ok := scanJSONString(line, i)
		if !ok {
			return nil, false
		}
		i = skipJSONWS(line, next)
		if i >= len(line) || line[i] != ':' {
			return nil, false
		}
		i = skipJSONWS(line, i+1)
		if i >= len(line) {
			return nil, false
		}
		if len(key) == 4 && key[0] == 't' && key[1] == 'y' && key[2] == 'p' && key[3] == 'e' {
			if line[i] != '"' {
				return nil, false
			}
			val, _, vok := scanJSONString(line, i)
			if !vok {
				return nil, false
			}
			return val, true
		}
		next, ok = skipJSONValue(line, i)
		if !ok {
			return nil, false
		}
		i = skipJSONWS(line, next)
		if i >= len(line) {
			return nil, false
		}
		if line[i] == ',' {
			i = skipJSONWS(line, i+1)
			continue
		}
		return nil, false
	}
	return nil, false
}

func skipJSONWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(b []byte, start int) (content []byte, next int, ok bool) {
	if start >= len(b) || b[start] != '"' {
		return nil, 0, false
	}
	i := start + 1
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return b[start+1 : i], i + 1, true
		}
		if c == '\\' {
			i += 2
			continue
		}
		i++
	}
	return nil, 0, false
}

func skipJSONValue(b []byte, start int) (int, bool) {
	if start >= len(b) {
		return 0, false
	}
	switch b[start] {
	case '"':
		_, next, ok := scanJSONString(b, start)
		return next, ok
	case '{', '[':
		depth := 1
		i := start + 1
		for i < len(b) && depth > 0 {
			switch b[i] {
			case '"':
				_, next, ok := scanJSONString(b, i)
				if !ok {
					return 0, false
				}
				i = next
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
			i++
		}
		if depth != 0 {
			return 0, false
		}
		return i, true
	default:
		i := start
		for i < len(b) {
			switch b[i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return i, i > start
			}
			i++
		}
		return i, i > start
	}
}

// seekJSONLTail prepares a forward ReadTurns stream on r of total size fileSize.
// When fileSize > maxScanBytes, it seeks to fileSize-maxScanBytes and drains the
// leading partial line in bounded jsonlChunkBytes slices up to '\n'.
func seekJSONLTail(r io.ReadSeeker, fileSize, maxScanBytes int64) (int64, error) {
	if maxScanBytes <= 0 || fileSize <= maxScanBytes {
		return r.Seek(0, io.SeekStart)
	}
	start := fileSize - maxScanBytes
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return 0, err
	}
	var scratch [jsonlChunkBytes]byte
	pos := start
	for {
		n, err := r.Read(scratch[:])
		if n > 0 {
			if nl := bytes.IndexByte(scratch[:n], '\n'); nl >= 0 {
				next := pos + int64(nl) + 1
				if _, serr := r.Seek(next, io.SeekStart); serr != nil {
					return 0, serr
				}
				return next, nil
			}
			pos += int64(n)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return pos, nil
			}
			return 0, err
		}
	}
}

// scanJSONLForward reads lines sequentially from r starting at the current seek
// offset, stopping cleanly when maxBytes > 0 and maxBytes have been consumed or
// when fn returns false. Lines exceeding MaxJSONLLineBytes are drained in
// bounded jsonlChunkBytes slices without buffering them in memory.
// Returns the byte offset immediately after the last complete line passed to fn.
func scanJSONLForward(r io.ReadSeeker, maxBytes int64, fn func(line []byte) bool) (int64, error) {
	return scanJSONLForwardCtx(context.Background(), r, maxBytes, fn)
}

func scanJSONLForwardCtx(ctx context.Context, r io.ReadSeeker, maxBytes int64, fn func(line []byte) bool) (int64, error) {
	startPos, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	if ctx != nil && ctx.Err() != nil {
		return startPos, ctx.Err()
	}
	var chunk [jsonlChunkBytes]byte
	var lineBuf []byte
	oversized := false
	pos := startPos
	var consumed int64
	lineEndPos := startPos

	emitLine := func(raw []byte, endOff int64) bool {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		line := bytes.TrimSuffix(raw, []byte{'\r'})
		lineEndPos = endOff
		if len(bytes.TrimSpace(line)) == 0 {
			return true
		}
		return fn(line)
	}

	for {
		if ctx != nil && ctx.Err() != nil {
			return lineEndPos, ctx.Err()
		}
		if maxBytes > 0 && consumed >= maxBytes {
			return lineEndPos, nil
		}
		toRead := len(chunk)
		if maxBytes > 0 && int64(toRead) > maxBytes-consumed {
			toRead = int(maxBytes - consumed)
		}
		n, rerr := r.Read(chunk[:toRead])
		if n > 0 {
			data := chunk[:n]
			consumed += int64(n)
			base := pos
			pos += int64(n)
			for len(data) > 0 {
				nl := bytes.IndexByte(data, '\n')
				if nl < 0 {
					if !oversized {
						if len(lineBuf)+len(data) > MaxJSONLLineBytes {
							oversized = true
							lineBuf = lineBuf[:0]
						} else {
							lineBuf = append(lineBuf, data...)
						}
					}
					break
				}
				part := data[:nl]
				endOff := base + int64(nl) + 1
				base += int64(nl) + 1
				data = data[nl+1:]
				if oversized {
					oversized = false
					lineBuf = lineBuf[:0]
					lineEndPos = endOff
					continue
				}
				if len(lineBuf) == 0 {
					if len(part) > MaxJSONLLineBytes {
						lineEndPos = endOff
						continue
					}
					if !emitLine(part, endOff) {
						if ctx != nil && ctx.Err() != nil {
							return lineEndPos, ctx.Err()
						}
						return lineEndPos, nil
					}
					continue
				}
				if len(lineBuf)+len(part) > MaxJSONLLineBytes {
					lineBuf = lineBuf[:0]
					lineEndPos = endOff
					continue
				}
				lineBuf = append(lineBuf, part...)
				cont := emitLine(lineBuf, endOff)
				lineBuf = lineBuf[:0]
				if !cont {
					if ctx != nil && ctx.Err() != nil {
						return lineEndPos, ctx.Err()
					}
					return lineEndPos, nil
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if !oversized && len(lineBuf) > 0 {
					if !emitLine(lineBuf, pos) && ctx != nil && ctx.Err() != nil {
						return lineEndPos, ctx.Err()
					}
				}
				return lineEndPos, nil
			}
			return lineEndPos, rerr
		}
	}
}

// scanJSONLBackward scans \n-aligned lines in r backwards over [minOffset, startOffset),
// passing lines newest-to-oldest to fn until fn returns false, minOffset is reached,
// or maxBytes > 0 bytes have been scanned. Lines exceeding MaxJSONLLineBytes are
// discarded in bounded jsonlChunkBytes slices without buffering them in memory.
// Returns the lowest byte offset already delivered to fn (or skipped as oversized).
func scanJSONLBackward(r io.ReadSeeker, startOffset, minOffset, maxBytes int64, fn func(line []byte) bool) (int64, error) {
	return scanJSONLBackwardCtx(context.Background(), r, startOffset, minOffset, maxBytes, fn)
}

func scanJSONLBackwardCtx(ctx context.Context, r io.ReadSeeker, startOffset, minOffset, maxBytes int64, fn func(line []byte) bool) (int64, error) {
	if minOffset < 0 {
		minOffset = 0
	}
	if startOffset <= minOffset {
		return startOffset, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return startOffset, ctx.Err()
	}
	var chunk [jsonlChunkBytes]byte
	// carry holds the trailing partial line bytes (in normal forward order) from
	// chunks read closer to startOffset.
	var carry []byte
	oversized := false
	pos := startOffset
	var scanned int64
	lowestDelivered := startOffset

	emitLine := func(raw []byte, lineStart int64) bool {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		line := bytes.TrimSuffix(raw, []byte{'\r'})
		lowestDelivered = lineStart
		if len(bytes.TrimSpace(line)) == 0 {
			return true
		}
		return fn(line)
	}

	prependCarry := func(part []byte) {
		if oversized {
			return
		}
		if len(part)+len(carry) > MaxJSONLLineBytes {
			oversized = true
			carry = carry[:0]
			return
		}
		if len(carry) == 0 {
			carry = append(carry, part...)
			return
		}
		oldLen := len(carry)
		newLen := oldLen + len(part)
		if cap(carry) >= newLen {
			carry = carry[:newLen]
			copy(carry[len(part):], carry[:oldLen])
			copy(carry[:len(part)], part)
			return
		}
		buf := make([]byte, newLen)
		copy(buf, part)
		copy(buf[len(part):], carry)
		carry = buf
	}

	firstChunk := true
	for pos > minOffset {
		if ctx != nil && ctx.Err() != nil {
			return lowestDelivered, ctx.Err()
		}
		if maxBytes > 0 && scanned >= maxBytes {
			return lowestDelivered, nil
		}
		readSize := min(pos-minOffset, int64(len(chunk)))
		if maxBytes > 0 && readSize > maxBytes-scanned {
			readSize = maxBytes - scanned
		}
		chunkStart := pos - readSize
		if _, err := r.Seek(chunkStart, io.SeekStart); err != nil {
			return lowestDelivered, err
		}
		n, err := io.ReadFull(r, chunk[:readSize])
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return lowestDelivered, err
		}
		if n == 0 {
			break
		}
		pos = chunkStart
		scanned += int64(n)
		data := chunk[:n]

		// Trim a single trailing newline at startOffset so we don't emit a bogus empty line.
		if firstChunk && len(data) > 0 && data[len(data)-1] == '\n' {
			data = data[:len(data)-1]
		}
		firstChunk = false

		for {
			nl := bytes.LastIndexByte(data, '\n')
			if nl < 0 {
				prependCarry(data)
				break
			}
			part := data[nl+1:]
			lineStart := chunkStart + int64(nl) + 1
			data = data[:nl]

			if oversized {
				oversized = false
				carry = carry[:0]
				lowestDelivered = lineStart
				continue
			}
			if len(carry) == 0 {
				if len(part) > MaxJSONLLineBytes {
					lowestDelivered = lineStart
					continue
				}
				if !emitLine(part, lineStart) {
					if ctx != nil && ctx.Err() != nil {
						return lowestDelivered, ctx.Err()
					}
					return lowestDelivered, nil
				}
				continue
			}
			if len(part)+len(carry) > MaxJSONLLineBytes {
				carry = carry[:0]
				lowestDelivered = lineStart
				continue
			}
			prependCarry(part)
			cont := emitLine(carry, lineStart)
			carry = carry[:0]
			if !cont {
				if ctx != nil && ctx.Err() != nil {
					return lowestDelivered, ctx.Err()
				}
				return lowestDelivered, nil
			}
		}
	}

	// Emit the oldest line starting at minOffset if we reached minOffset cleanly
	// (no unconsumed bytes before it).
	if pos == minOffset && !oversized && len(carry) > 0 {
		if !emitLine(carry, minOffset) && ctx != nil && ctx.Err() != nil {
			return lowestDelivered, ctx.Err()
		}
	}
	return lowestDelivered, nil
}
