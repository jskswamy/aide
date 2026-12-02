# rtk usage per profile

## Intent (problem statement)

rtk rewrites the shell commands an agent runs so their output costs
fewer tokens, and records each command's savings in a tracking
database. The user installs rtk's agent hook (`rtk hook claude` in the
agent's settings, set up outside aide, for example by Skillshare); aide
launches the agent, and the hook runs inside aide's sandbox.

Under aide every profile (default, work, personal, ...) writes to the
same database, so `rtk gain` shows one mixed number. Required: the
savings of each profile, and the combined savings across all of them.

A review of the first rtk capability
([PR #42](https://github.com/jskswamy/aide/pull/42)) found that it
grants rtk's whole data dir writable. That dir also holds rtk's trust
store (`trusted_filters.json`, which decides whether a repo's own
filters apply) and, on macOS, its config and filters. rtk uses all three
outside the sandbox too, so a prompt-injected agent could change what
rtk shows the user in their own terminal. This design fixes that as
part of the same change.

A *capability* is a named bundle of sandbox grants that aide turns on
per profile (`--with`/`--without`, `capabilities:`). Some are
*auto-included*: aide turns them on when their tool is set up.

## Goals

- When the `rtk` capability is active and the session has a profile
  name, every command the session's rtk hook rewrites is recorded in
  that profile's own database, with the sandbox on or off.
- `aide rtk gain` shows one row per profile, a row for usage recorded
  outside aide, and a combined total.
- A sandboxed agent can write its own profile's rtk files and nothing
  else of rtk's: not the trust store, not config, not other profiles'
  databases.

## Non-goals

- Moving existing history into profiles. History recorded before this
  change stays in rtk's shared `history.db`, reported as "outside aide".
- Per-project tables (`rtk gain --project` covers one profile through
  `--profile`).
- Machine-readable output for the combined view.
- rtk hooks for codex/opencode, rtk telemetry, rtk's LLM proxy.

## Anti-goals

- An agent able to change what rtk shows the user outside the sandbox
  (trust store, global filters, config).
- Totals that count a command twice.
- aide depending on rtk's internal SQLite schema.

## Constraints

Checked against rtk 1.2.1 source (`src/core/user_dirs.rs`,
`tracking.rs`, `tee_file.rs`, `retriever.rs`, `analytics/gain.rs`,
`constants.rs`) unless noted.

- rtk's data dir is `~/Library/Application Support/rtk` on macOS and
  `~/.local/share/rtk` on Linux (Rust `dirs` crate; on Linux it
  follows `XDG_DATA_HOME`). On macOS the config (`config.toml`,
  `filters.toml`) is in the same dir; on Linux it is `~/.config/rtk`.
  The trust store is `trusted_filters.json` in the data dir.
- rtk reads `RTK_DB_PATH` (tracking DB), `RTK_TEE_DIR` (tee spool:
  full output of commands it filtered) and `RTK_RECALL_DB` (recall
  stats) before its config file and defaults.
- rtk keeps working when it cannot read or write its data dir: it falls
  back to default settings and skips tracking. *Observed on macOS* in
  an aide sandbox with no rtk capability (`rtk git status` and
  `rtk ls` ran; `rtk config` showed defaults). **Linux: not yet
  observed**; checked by hand before merge (plan Task 3).
- `rtk gain --format json` prints a `summary` object with
  `total_commands`, `total_input`, `total_output`, `total_saved`,
  `total_time_ms` (sums) and two averages that can be recomputed from
  them. `rtk gain --project` is a flag without a value.
- aide skips a writable or denied path that does not exist at launch,
  so a deny rule cannot protect a file rtk has not created yet (aide
  source, `internal/sandbox/policy.go`).
- Agent hooks inherit the agent's environment, so env set at launch
  reaches `rtk hook claude` and the commands it rewrites.

## Alternatives considered

Attribution:

- **A. One shared database, sorted by folder afterwards.** rtk stores the
  folder each command ran in, and aide can match folders to profiles. It
  keeps past history, but rtk's CLI cannot list folders, so aide would
  read rtk's SQLite file directly (new dependency, tied to a schema rtk
  changes), and it misattributes `--profile` overrides and folders that
  no longer exist.
- **B. One database per profile, summed for the combined view.**
  Picked. The profile is fixed when the command runs, not guessed from
  folders afterwards; aide only uses rtk's public JSON. History from
  before the change cannot be split by profile.
- **Upstream profile tag in rtk.** Rejected: it needs an rtk schema
  change aide does not control, and does nothing for installed 1.2.x.
- **rtk as an `aide usage` backend.** Rejected: a usage backend maps one
  env var per harness and runs one report; rtk needs one database per
  profile and a sum across them.

Protecting rtk's shared files:

- **Writable data dir plus deny rules.** Rejected: aide drops deny rules
  for files that do not exist yet, so an agent could create the trust
  store.
- **Read-only grant on the shared dirs.** Rejected: it exposes the trust
  store and other profiles' databases and tee spools to reads.
- **No access; a writable dir per profile.** Picked.

## Design

`<profile-dir>` below is `<rtk data dir>/profiles/<name>`, where
`<name>` is aide's existing dir-name rule for profiles
(`configDirName`, exported as `config.ProfileDirName`): characters
outside `[a-zA-Z0-9_-]` become `-`, cut to 64 characters.

### 1. The rtk capability

- The sandbox gets **no access** (read or write) to rtk's shared data
  or config dirs. With the env below pointing into `<profile-dir>`, rtk
  needs nothing there. This is a behaviour change from PR #42: rtk in a
  session now runs on default settings instead of the user's config.
- `<profile-dir>` is the capability's one **writable** path, added at
  launch the way skillshare and terminal-browser add theirs (a dynamic
  path keyed on the capability), so the launch banner lists it.
  `aide cap` and `aide sandbox show` have no session profile and do
  not show it.
- aide creates `<profile-dir>` (and its `tee/`) at launch before the
  sandbox policy is built, since a missing writable path is skipped.
- Auto-include is unchanged from PR #42: on when rtk's data dir exists.
  `docs/capabilities.md` says to run `rtk gain` once outside aide on a
  new machine, so the dir exists.

### 2. Env at launch

When the rtk capability is active and the profile name maps to a
non-empty `<name>`, the launcher sets:

- `RTK_DB_PATH=<profile-dir>/history.db`
- `RTK_TEE_DIR=<profile-dir>/tee`
- `RTK_RECALL_DB=<profile-dir>/recall.db`

Precedence:

1. A variable the profile's own `env:` sets is left alone; the user
   grants that path with `writable_extra` and it is not in
   `aide rtk gain`'s table.
2. A variable in `never_allow_env` is not set.
3. Otherwise aide's value replaces any value inherited from the shell.

This applies with the sandbox on or off. With `--without rtk` nothing
is set and no dir is created. A session with no profile name gets no
variables: unsandboxed, rtk writes to its shared `history.db`
("outside aide"); sandboxed, those commands are not recorded.

The statusline preview shows the same variables, without creating
anything.

### 3. `aide rtk gain`

Run outside an aide session.

- **No arguments:** list the dirs under `<rtk data dir>/profiles/`,
  each labelled by its dir name, plus rtk's shared `history.db`,
  labelled "outside aide". For each one whose `history.db` exists, run
  `rtk gain --format json` with its `RTK_DB_PATH` and
  `RTK_RECALL_DB`, and read `summary`. Print one row each (profile,
  commands, tokens in, tokens saved, savings %) and a Total row: sums,
  with savings % recomputed as saved / input.
- **`--profile <name> [rtk gain flags...]`:** run rtk's own
  `rtk gain` with that profile's three variables and pass every
  following argument through (`--graph`, `--history`, `--project`,
  `--format json`, ...). `<name>` must be a profile in aide's config.
- Any other argument without `--profile` is an error.

Failures:

- rtk's data dir missing: one-line error naming the dir and saying to
  run `rtk gain` once outside aide; exit 1.
- rtk not on PATH: the install hint; exit 1.
- `--profile` for a profile with no `history.db` yet: an error saying
  it has no history yet; exit 1.
- A source that cannot be read (permission denied, rtk fails, output
  without `summary`): an error row naming the reason; the other rows
  and the total still print. A missing file is the only "absent" case.
  Inside a sandbox other profiles' rows show as unreadable.

## Known limits

- History from before this change cannot be split by profile.
- Profile names that map to the same `<name>` (letter case on macOS,
  other characters, the 64-character cut) share one database.
- An agent can rewrite its own profile's database, and so its own row.
- On a new machine nothing is recorded until rtk's data dir exists.
- rtk on Linux with `XDG_DATA_HOME` set uses a different data dir; aide
  uses the default one.
- aide depends on three rtk env var names and the `summary` field
  names; if rtk renames them, rows show an error rather than zeros.

## Left to the builder

- Code placement and names beyond those above.
- Table layout and number formatting.
- Tests; at minimum: the three variables and their precedence, the
  capability grants only `<profile-dir>` and nothing else under rtk's
  data or config dirs, empty names, summing with the recomputed
  percent, and each failure above.
