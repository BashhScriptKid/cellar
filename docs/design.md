# Cellar — design notes

Why the tool is shaped this way. The README says what Cellar does; this says what
it refuses to do, and what it learned the hard way. It describes the design the
Go implementation in this repository realises, derived from a working reference
pool of three prefixes and a shell prototype.

## The trap

One `~/.wine` shared by everything. It is not laziness — keeping several prefixes
is miserable: each one is a fresh installer run, each one duplicates its
libraries, and none of them can be rebuilt. So people keep one, and after a year
it has been through twelve installers and something in it is broken with no way
back except starting over, which costs every application at once.

Cellar's claim is that several thin, stateless containers are **cheaper and
calmer** than one fat one. Everything below follows from that one stance:

> **A prefix is a build product.** Nothing durable lives only inside
> `Prefixes/<name>`. Deleting one must cost nothing but time.

The test applied to every proposed change, including features that look
obviously useful:

> Does it lower the cost of *not* using one big prefix? A feature that only
> helps the pool while adding bookkeeping fails that test.

## Goals and non-goals

Goals:

- **Prefixes are stateless.** A prefix is a projection: read-only lower layer,
  throwaway session upper, reconstructed from its manifest.
- **App state is portable.** An app's registry footprint travels with it in
  `Support/Applications/Registries/<app>/`, so a rebuild, a new prefix, or a
  second prefix finds its licence, preferences and associations intact.
- **Several prefixes must be no more miserable than one.** One command to
  create, one to launch, one to see what lives where.
- **No storage compromise.** Payloads shared by symlink, immutable libraries
  deduped by hardlink, mutable state never shared by inode.
- **The monolith stays possible but must not be the convenient default.**
- **Reinstalling an app into the pool's shape is acceptable**, and preferred
  over carrying legacy per-prefix state.

Non-goals, stated plainly because it is tempting to assume otherwise:

- **Not a security boundary.** `run` is a filesystem sandbox. Network, GPU,
  audio and devices pass through.
- **Not hardened against a hostile manifest.** Manifests are trusted.
- **Isolation is epiphenomenal.** Prefixes do not see each other because of
  where they live and what a session mounts, not because anything enforces it.

## CFH — the Cellar File Hierarchy

Immutable system layer, shared payload layer, per-user state layer, disposable
container layer. The name is deliberate: *Hierarchy*, not *Standard*. CFH
describes this pool. It is not a specification, claims no standardisation, and
has no affiliation with FHS, macOS or GNUstep.

Where it matches them it converged on the same shape independently — all of them
answer the same question, *what happens when containers multiply but their
payloads should not?*, asked here of `WINEPREFIX` instead of an application
bundle:

| Idea | macOS | GNUstep | Cellar |
| --- | --- | --- | --- |
| Immutable, versioned system layer | `/System/Library` | `GNUstep/System` | `System/` |
| Shared payload, one copy per machine | `/Applications/*.app` | `GNUstep/Local` | `Applications/` |
| Per-user state outside the container | `~/Library/{Preferences,Application Support}` | `~/GNUstep/Library` | `Support/Applications/{Internal,Protected,Private,Public}` |
| The disposable container | the `.app` bundle shell | the `.app` bundle shell | `Prefixes/<name>` |
| Replace without losing state | delete and reinstall the `.app` | same | `compose --rebuild` |

The transferable insight is the one `WINEPREFIX` violates: a container should
hold *only* ephemeral runtime state, because everything durable — binaries, user
data, per-app configuration — belongs in a layer that outlives it. A bundle is
replaceable precisely because it is not where your preferences live.

Where the analogy stops: an `.app` is signed and sealed as one unit, so its
payload cannot drift. A prefix has no such guarantee, which is why the
runtime/prefix hygiene rules below exist at all.

## Filesystem model

```text
/Windows
├── Applications/                 rw, pool-level app payloads
├── Prefixes/                     disposable WINEPREFIXes
│   └── .manifests/<name>.toml    what each prefix is made of
├── System/                       versioned components, read-only inside run
│   ├── Wine/<version>/
│   ├── DXVK/ VKD3D/ D3DX9/ Fonts/
│   ├── Mono/ Gecko/ Dotnet/ Winetricks/
│   └── Visual CXX/{x64,x86}      MS VC++/CRT, sha256 MANIFEST
├── Support/                      persistent data
│   ├── Applications/
│   │   ├── Internal/             AppData/Local
│   │   ├── Protected/            AppData/LocalLow   (low-integrity; Unity saves)
│   │   ├── Private/              AppData/Roaming
│   │   ├── Public/               ProgramData
│   │   └── Registries/<app>/     per-app registry fragments (System, User)
│   ├── Prefixes/                 prefix-scoped state
│   │   ├── Registries/<prefix>/  fragments captured for a whole prefix
│   │   ├── Core/<prefix>/        hives as a fresh compose left them
│   │   ├── Profile/<prefix>/     externalised %USERPROFILE% dirs
│   │   ├── Libraries/<prefix>/   native DLLs an installer dropped in
│   │   └── Mounts/<prefix>/      hosts paths this prefix binds, one per alias
│   ├── Fonts/                    extracted fonts, shared by every prefix
│   └── Cache/                    everything here must be safe to delete
│       ├── Temp/<prefix>/        windows/temp and AppData/Local/Temp target
│       └── Base/<prefix>.*.reg   legacy core location; emptied by migrate-core
├── Unix/                         host directories exposed to Windows apps
└── User/                         the single home a sandboxed app sees
```

Invariants:

- `Prefixes/<name>` holds only ephemeral Wine state plus links/installs from the
  pool. Deleting it must not lose persistent data.
- `System` is read-only inside `run`. Components are either symlinked into the
  prefix (DLL/font sets) or installed into it (MSIs, winetricks).
- `Support/Applications/{Internal,Protected,Private,Public}` is mutable user data:
  it must never be hardlink-deduped. The four buckets are Windows' four AppData
  locations: Local, LocalLow, Roaming, ProgramData. `LocalLow` was missing at
  first, which meant `verify` could not report it and `--rebuild` discarded it in
  silence — the reason the bucket is named after what it holds rather than after a
  tier of privacy.
- `Support/Applications/Registries/` is part of the pool's source of truth. Never
  symlinked into a prefix, never deduped.
- `Support/Cache/` is runtime state: never shared by inode, never referenced from
  a manifest as payload, and deleting it must never change behaviour — see "what
  lives under Support" for the one entry that currently breaks that promise.
- `User/` must be a real directory. `bwrap` refuses to mount over a symlink
  destination.

## The pool's shape

The Cellar File Hierarchy is a fixed list — `Applications/`, `NT Objects/`,
`Prefixes/`, `Profile/`, `Support/…`, `System/`, `Unix/`, `User/` — and it exists
whether or not anything is in it. The list lives in `internal/cfh` as relative
paths, so the code, the fixture pools and this document cannot disagree about it,
and `Layout.PoolDirs()` is that list resolved against a root.

Every verb that writes to a pool lays it down first (`EnsurePoolDirs`), because
the alternative is what the pool had before: each verb creating the pieces it
happened to need, so its shape depended on which commands had been run in it. A
dry run does not: `-n` changes nothing, including the shape.

`verify` is read-only, so instead it reports what is missing — an empty
`NT Objects/` says "no view is mounted" and an empty `Profile/` says "no shared
home yet", but a *missing* one says the pool was assembled by hand.

## Where a badly behaved installer's files go

Not every installer uses Program Files and AppData. Cellar's answer is a fixed
order of passes, each claiming one shape of state, ending with a sweep:

| Pass | Claims | Pool home |
| --- | --- | --- |
| `Applications` | `Program Files`, `Program Files (x86)`, and directories at the drive root (`C:\Games\`, `C:\GOG Games\`, `C:\<Vendor>\`) | `Applications/<app>` |
| `Libraries` | native DLLs in `system32`/`syswow64` the runner does not ship | `Prefixes/Libraries/<prefix>` |
| `Fonts` | installed `.ttf`/`.otf` | `Fonts/` |
| `Profile` | every non-empty directory in a user's home, `Public` included | `Prefixes/Profile/<prefix>` |
| `DOSMaps` | drive letters beyond the generated ones | `[dosdevices]` |
| `AppData` | the four AppData locations | `Applications/{Internal,Protected,Private,Public}` |
| `Cache` | `windows/temp`, `windows/Installer`, the two user `Temp` dirs | `Cache/<prefix>/<drive_c path>` |
| `Anomalies` | whatever is left, at the highest unclaimed boundary | `Prefixes/Anomalies/<prefix>/<drive_c path>` |

Two of these deserve their reasoning stated.

**Cache is a mirror, not a bucket.** `Support/Cache/<prefix>/` keeps the drive_c
path (`windows/Installer`, `users/<u>/AppData/Local/Temp`), so one `rm -rf` of a
prefix's cache is unambiguous, and a missing directory means "nothing to link"
rather than "empty". `windows/Installer` is the reason the pass exists at all: it
holds the MSI metadata an app needs to repair or uninstall itself, which is state
in everything but name. It lives in Cache because the user may still decide it is
disposable.

**The sweep stops at windows/.** `windows/` is Wine's and the component
installers'; wineboot recreates `explorer.exe`, `help/`, `mono/` and the rest on
demand. Sweeping them into `Anomalies/` would leave a prefix full of links to
files wineboot is about to write again, for no gain. The exception is a
configuration file there (`.ini`, `.cfg`, `.dat`, `.xml`, licences) — settings and
licences are the one thing in `windows/` that a rebuild cannot regenerate. Logs
(`.txt`) are explicitly not kept: that is what they are.

The boundary rule makes the sweep self-maintaining: a whole rogue directory moves
in one piece and one symlink goes back in its place, so writes into that subtree
keep landing in the pool. A path inside a container (`windows/`, `users/<user>`)
is handled individually, which is how a stray `ntuser`-adjacent file is caught
without dragging `system32` along with it.

Inside a user's home, the sweep leaves a directory alone if `Profile` would claim
it, and ignores Wine's files (`NTUSER.DAT`, `ntuser.ini`, `desktop.ini`).

## What drift reports

`verify` and `--rebuild` ask the same question: what state would a rebuild
silently take away? The answer is now five lists, not one:

- AppData directories still inside the prefix
- profile directories still inside the prefix
- cache directories still inside the prefix
- unclaimed `drive_c` paths (what the sweep would move)
- native DLLs the runner does not ship (reported, **not** a blocker)

The last one is informational on purpose. The pool records no file baseline, so
nothing distinguishes an installer's DLL from one a component install wrote;
calling every prefix with dotnet installed a pet would make `--force` routine,
and a warning you always ignore is worse than one you act on. The fix is a file
baseline beside `core.toml`, and until that exists this stays a note.

## What is tested, and what is only exercised

The default suite never starts Wine: it must run on a machine that has none. That
leaves a whole class of behaviour — the payload installers, capture, the overlay
session, folding — that only runs by hand. `make compose_test` closes it for the
one loop that matters, and `make deep_test` runs the whole suite with it open:

```text
compose a real prefix  ->  write HKCU through a session  ->  fold the fragment
   ->  capture  ->  verify is quiet  ->  compose --rebuild  ->  read the value back
```

It takes a couple of minutes and writes the *real* behaviour of the pool into the
test, not a simulation of it.

`compose_test` is that test; `deep_test` is the same suite as `test` with the door
open, so CI can run either the fast one or all of it.

Three things it found while being written:

- A prefix re-execs `cellar` inside the sandbox, and the sandbox replaces `/tmp`
  and `/home` with empty tmpfs. A binary living in either place was invisible
  inside, so the session died with ENOENT *after* the prefix had been mounted.
  `run` now copies itself to the runtime directory when that would happen.
- Wine offers to install Wine Mono (and Gecko) whenever something loads
  `mscoree`, and it does that with a download dialog. A prefix Cellar composed was
  getting **228 MB of Wine Mono it had never asked for**, and anything opening that
  prefix outside Cellar — `winecfg`, a `wine` command typed by hand — could be
  asked again. So a prefix that does not declare `mono` now says so in its own
  registry, in `HKCU\Software\Wine\DllOverrides`: `mscoree` and `mshtml`
  `disabled`. That is the prefix answering the question, not an environment
  variable covering only the processes Cellar starts. A prefix that does declare
  `mono` gets the payload from `System/Mono`, off the network.
  `wineboot` additionally runs with the same overrides and no `DISPLAY`, and a
  bootstrap that hangs (it has been seen stuck in `InstallHinfSection`) fails after
  `CELLAR_BOOTSTRAP_TIMEOUT` (15m) rather than waiting forever.
- `wineboot` gives every shell folder an empty subdirectory (`Pictures/Screenshots`),
  so "not empty" reported a freshly composed prefix as holding state a rebuild
  would destroy. `HasContent` asks what Cellar means: is there a file anywhere.

And one thing it documents rather than fixes: session fragments live under
`Support/Applications/Registries/<session key>/`, and `compose` replays only those
belonging to apps the manifest declares. A write folded under a key nobody declares
is not restored — so `verify` now says so out loud, instead of letting the rebuild
drop it in silence.

## A view of the object manager

`cellar nt_objectmount <prefix>` projects a prefix's NT object manager namespace
read-only at `/Windows/NT Objects/<prefix>/`, so `\BaseNamedObjects`, `\Device`,
`\Sessions` and `\??` can be read with `ls`, `find` and `cat` instead of guessed
at. `cellar nt_objectumount <prefix>` (or `--all`) takes it down.

It is a **projection**, and saying exactly what that means is the whole design:

- **Wine keeps the namespace in wineserver's memory.** There is no `/proc` node,
  no socket that speaks it, and it is not a filesystem. So the view is built by
  asking from the inside: a 19 KB PE probe (`internal/ntobjects/probe/`) calls
  `NtOpenDirectoryObject` / `NtQueryDirectoryObject` from `\` and prints
  `<path>\t<type>\t<target>`. Both widths are embedded in the binary, because a
  win32 prefix can only run the 32-bit probe.
- **The probe is part of the binary, so it never lands in the pool.** It is written
  to `$XDG_RUNTIME_DIR/cellar/tools/` when it is needed, and a session already
  binds that directory, so Wine sees it as a `Z:` path with no extra arguments.
  `System/` is the component layer — payloads a prefix consumes, immutable by rule
  — and a copy of a byte blob from the executable would be a second source of truth
  that goes stale the first time the binary is upgraded.
- **The probe runs through `run`, not beside it.** It is a Windows process, so it
  goes where every other Windows process goes: a discarding overlay session
  (`cellar run --discard <prefix> <probe> -- -o <path>`). The prefix on disk is
  untouched whatever the probe does, the session folds no registry fragment
  because a tool is not an app, and no core hive is needed because there is no
  baseline to diff against. The answer is written to a pool path that the sandbox
  already binds, rather than piped back through `unshare` and `bwrap`, which
  cannot be captured.
- **Directories are directories, links are links.** A `SymbolicLink` object
  becomes a POSIX symlink whose target is the NT path it points at, translated to
  a relative path *inside the view* so following it as far as the view goes
  works. Two cases stay raw and dangle on purpose: a volume mount point
  (`\??\C: -> \??\C:\`), which is a link to itself that only the kernel's mount
  manager can resolve, and the offline drive letters, which name host paths.
- **Everything else is a file.** A mutant, event, section, device or port becomes
  a `0444` file that answers with a TSV summary: `nt_path`, `type`,
  `session` (`kernel` or the session number).
- **`/` inside an NT name is escaped** as `%2F`. NT names cannot contain the
  namespace separator, but they can contain a slash, and a slash would break
  lookup.

`cellar run --discard` is the flag that makes a tool session possible: no
baseline, no fold, fragment directory pointed at a scratch path and deleted with
the session. It is what any future inspector or one-shot helper should use.

**Refresh is on a timer, not a watch.** A directory listing is reused for a TTL
(default 2s) before the probe runs again, because each probe costs one Wine
start-up. That is the honest trade: `ls -R` over a large tree does not spawn
hundreds of processes, and the view is at most a couple of seconds stale.

**When wineserver cannot be reached**, the mount does not fail: the view falls
back to what is readable from disk — the drive letters in `dosdevices/` and the
two registry roots — and marks the root with a `.offline` file that says so. A
thin view that admits it is thin beats a mount that refuses to appear.

**The projection goes; the place it appears stays.** `nt_objectmount` creates
`/Windows/NT Objects/<prefix>/` and `nt_objectumount` removes it, but
`/Windows/NT Objects/` itself is part of the pool's shape and is kept — an empty
directory there says "no view is mounted", which is useful information, and
recreating it on every mount would make the pool's shape depend on whether
anything happened to be looking. `compose` unmounts a view before it runs, because
compose replaces exactly the prefix state the view is projecting, and files
written into a live projection would vanish when it is unmounted.

There is no manifest field and no pool state here: a view is not state, it is a
lens on state. The lens holder goes; the shelf it stands on is part of the pool.

`Profile/` is the same kind of thing and follows the same rule: it is a declared
top-level pool directory, it exists whether or not a persona lives in it, and an
empty one says "no shared home yet" rather than being absence. Both are part of
the hierarchy laid down by any writing verb, and neither is ever removed by
Cellar.

## Shared profiles: one home for many prefixes

A save directory belongs to a persona, not to the prefix that happened to run the
game first. `/Windows/Profile/<name>/` is that persona: a directory of home
directories that any number of prefixes can present as their own `%USERPROFILE%`.

```text
/Windows/Profile/work/
├── Documents/
├── Saved Games/
└── .config/            (cross-platform apps keep dotfiles in the home too)
```

A manifest names one with `profile = "work"`; compose links each directory inside
it into `drive_c/users/<user>/`, and two prefixes naming the same persona point at
the same files. That is the whole feature: `compose --rebuild` on either prefix
changes nothing about them, and deleting a prefix takes none of them with it.

Three rules make it safe to reason about.

**The directory existing is the declaration.** As everywhere else in the pool, a
directory under `Profile/<name>/` is presented; no manifest field lists them, and
an empty directory counts, because an empty `Saved Games` is exactly what a new
persona looks like and the first save must land in the pool.

**One home per directory, or none.** If a prefix also extracted `Documents` for
itself under `Support/Prefixes/Profile/<prefix>/`, compose refuses to run and
names both paths. Two links to one path is two sources of truth, and the failure
mode is silent: whichever wrote last wins and the other copy rots. `cellar adopt
--profile work` avoids the situation by moving the prefix's own extraction into
the persona instead of leaving a second copy behind.

**State written outside a session is never deleted to make a link.** If
`drive_c/users/<user>/Documents` is a real non-empty directory, compose warns and
leaves it. That is the same call `LinkProfile` makes, for the same reason.

`Profile/` sits at the top level rather than under `Support/` because it is
pool-wide payload like `Applications/`, not the state of one prefix: nothing under
`Support/` is expected to outlive the prefix that owns it, and a persona is
exactly the thing that does.

## Adopting a prefix that existed before Cellar

`cellar adopt <prefix>` runs the whole extraction chain — apps out of `Program
Files`, `%USERPROFILE%` directories, fonts, native DLLs, AppData, then a registry
capture — and rewrites the manifest with what it found, so `compose --rebuild`
puts it all back. It is a dry run unless `--apply`.

Two things it refuses to guess. A launcher-managed prefix is left alone unless
`--force`, because its launcher owns the prefix and would fight `compose`. And
extraction is one-way by design: the files move into the pool and are symlinked
back, so the prefix keeps working but the pool is now the copy that matters.

## What lives under Support

Three places a fact can live, and the rule for choosing between them:

> **A manifest field** is justified when the fact is *unobservable* from the pool.
> **A hierarchy entry** is justified when the fact is a *new kind* of state, and
> `verify` can check its placement.
> **Everything else** should be recovered by the mechanism, because anything
> written twice drifts.

That ordering matters. A field is bookkeeping a person has to maintain; a
directory that exists is self-describing. The manifest should stay
**regenerable from the pool by `import`**: `runner`, `arch`, `apps` and
`appdata` all are, because they leave traces (a symlink, an installed tree, a
fragment). A field that `import` cannot reproduce makes the manifest
irreplaceable, so it has to be rare and explicit.

### When a directory is the declaration

The same question applies to the manifest, and the answer is to add a *field* only
when the pool cannot already say the same thing. The test for a manifest key is:

1. **It changes what a command does**, not what a person would like noted.
2. **It cannot be derived from the pool.** Anything readable from the filesystem
   belongs in the filesystem, because a declaration that disagrees with reality is
   the drift this design exists to remove. This is the same reason attribution is
   structural (see registry fragments) rather than an allowlist in a config file.
3. **It varies per prefix or per app.** A value every manifest would set to the
   same thing is a default, an environment variable, or a convention — not a key.

Worked example, preserving `Documents` across `--rebuild`: **no manifest field.**
The rule is that `Support/Prefixes/Profile/<prefix>/<name>` is linked into the
prefix's user profile as `<name>`. The presence of the directory *is* the
declaration, so `compose` reconciles it in both directions with no list to keep in
sync: a directory someone created is linked on the next compose, and one they
deleted stops being linked. `preserve = ["Documents"]` would have been a second
copy of the same fact, and the copy would drift.

The escape hatch is `[env]`, because intent that has no on-disk footprint cannot be
derived from anything: `DXVK_HUD = "fps"` has to be written down somewhere. Keep it
small, validated, and the last resort — not a place to restate what `compose`
already computes from components.

`Support/` is keyed by **who owns the state**:

| Bucket | Owner | Contents |
| --- | --- | --- |
| `Applications/<app>/` | one application | payloads, AppData buckets |
| `Applications/Registries/<app>/` | one application | fragments a session folded |
| `Prefixes/<prefix>/` | one prefix | state that belongs to the prefix as a whole |
| `Cache/` | nobody | anything reconstructible |
| `Prefixes/Anomalies/<prefix>/` | prefix | state an installer put somewhere no rule expects |
| `User/` | the Windows user | the single `$HOME` a sandboxed app sees |

Three tests for a place under `Prefixes/`, all of which must hold:

1. **Irrecoverable.** Nothing regenerates it. If `compose` can recreate it, it is
   cache and belongs in `Cache/`.
2. **Load-bearing.** Losing it silently breaks a fold, a drift measurement, or a
   rebuild. "Nice to keep" is not a reason.
3. **Prefix-scoped.** Keyed by one prefix, not by an app (`Applications/`) or by
   the user (`User/`). State that is really per-app or per-user does not become
   prefix state by being convenient.

Every entry states what breaks without it:

| Path | If deleted |
| --- | --- |
| `Prefixes/Registries/<prefix>/{System,User}.reg` | `compose` seeds nothing back, `--rebuild` loses the captured state, `verify` calls the prefix undescribed |
| `Prefixes/Core/<prefix>/core.toml` | the core's provenance; without it the core is not trusted as a reference and `--rebuild` stays refused. `cellar capture` rebuilds the core and writes it |
| `Prefixes/Core/<prefix>/{system,user}.reg` | every later fold fails — `absorb` needs the core to compute a delta — and `InspectDrift` cannot measure anything. Only a fresh compose rewrites it: refreshing a populated prefix must not, or the core absorbs the drift it exists to detect. Cores left in `Support/Cache/Base/` are moved out by `cellar migrate-core` (or any compose); reads never fall back, so a stale copy cannot shadow a real core |
| `Prefixes/Profile/<prefix>/<user>/` | that user's `Documents` / `Saved Games`; the symlinks inside the prefix dangle |
| `Prefixes/Libraries/<prefix>/` | native DLLs the installer wrote: the prefix falls back to Wine builtins, and the app that needed them breaks |
| `Prefixes/Mounts/<prefix>/<alias>` | the drive letter that points at it dangles; the host path is still declared in `[mounts]`, so `compose --refresh` recreates it |
| `Fonts/` | every prefix's custom fonts; `compose --refresh` cannot recreate them |
| `Cache/Temp/<prefix>/` | nothing; compose recreates it |
| `Cache/` as a whole | nothing, once baselines move out. That is an invariant to test, not to assume. |

**A core is only a reference if it says where it came from.** `core.toml` records
`fresh`, the runner and arch, the wineboot version, and when it was taken. A core
whose provenance is missing was not necessarily produced by a fresh `wineboot` —
it may be a snapshot of a prefix that had already drifted, in which case
comparing against it would hide exactly the drift it should reveal. Such a core is
reported as untrusted rather than assumed fresh; `primary` in the reference pool is
the worked example, its core having been taken by a `--refresh` before the
fresh-only rule existed. `cellar capture` fixes it: when a prefix has no core, or
one without provenance, capture builds a fresh `wineboot` baseline, installs it as
the core with provenance, and records only the delta as a fragment. That is how a
prefix that never went through `compose` — a launcher-managed one, say — acquires
a reference it can be measured against at all.

Two names, deliberately different, because they name different things: the
**core** is the prefix's registry as a fresh `compose` left it — the state
underneath the layers that use adds on top — while the **profile** is the set of
`%USERPROFILE%` directories a prefix keeps across rebuilds. The core is a
reference for diffs, not a backup: restoring it would drop everything folded into
fragments since. "Base" named neither, and being ambiguous it read as cache, which
is how the fold's reference ended up in the bucket that may be deleted.

### Considered, and why it is not a field or a directory

- **Preserved profile directories** (`Documents`, `Saved Games`, …). The idea is
  right and a `preserve = [...]` manifest field is wrong: once composed, the fact
  exists as a symlink into `Prefixes/Profile/<prefix>/`, so a field would be a
  second, staler answer to "is this preserved?". Mechanism instead: `compose`
  keeps any profile directory that is already a symlink into the pool, `import`
  reads that fact back, and a one-time `migrate-appdata --profile` moves it out
  and links it back — the same move-out/symlink-back that already handles
  AppData. Nothing to declare.
- **Per-prefix `$HOME`** (`Homes/<prefix>/`). Fails test 2, and fixes less than
  it appears to: `Documents` and `Saved Games` are `%USERPROFILE%\…` *inside*
  the prefix, not under `$HOME`. Sharing one home is a feature and most of the
  disk saving. `home_bind` stays a free manifest path; point it anywhere and own
  the consequences.
- **Config drop-ins** (`Overrides/<prefix>/`, e.g. `dxvk.conf`). DXVK looks beside
  the executable or at `DXVK_CONFIG_FILE`, so a game's conf already has a durable,
  shared home beside its payload in `Applications/<app>/`. Prefix-wide knobs are
  the unobservable case, so they are the legitimate use of `[env]` — bounded by
  refusing keys the mechanism owns (`WINEPREFIX`, `HOME`, `WINEDLLOVERRIDES`,
  `DISPLAY`) so nothing is specified twice.
- **Logs** (`Logs/<prefix>/`). Fails tests 1 and 2, and would be the
  fastest-growing occupant of the one bucket labelled never-delete. Sessions run
  on tmpfs and deliberately leave nothing behind; if retention is wanted it is
  cache (`Cache/Logs/<prefix>/`, capped, flag-enabled, `gc`-collected).

The enforcement, so this stays true rather than aspirational: `verify` compares
declaration with reality (declared app with no fragment, fragment for an app that
is not declared, `home_bind` that does not exist, symlink pointing outside the
pool), and an `import` round-trip test keeps the manifest regenerable — a field
that `import` cannot reproduce shows up there as a field that should not exist.

## Manifests are data

A manifest is TOML, not a script. Nothing is executed to read it, so `verify` and
`status` really are read-only, a typo is a parse error rather than a side effect,
and any tool that speaks TOML can generate, diff or validate one.

| Key | Meaning |
| --- | --- |
| `prefix` | Prefix directory name; defaults to the manifest name. |
| `runner` | Wine runner, relative to the pool root or absolute. **Required.** |
| `arch` | `win32` or `win64`. |
| `launcher` | Optional external launcher; `run` delegates to it when set. |
| `dxvk`, `vkd3d`, `vcxx` | Component dirs containing `{x64,x86}/*.dll`. |
| `fonts` | Component dirs containing `*.ttf`/`*.otf`. |
| `mono`, `gecko`, `dotnet` | Install-type components: MSIs, or a dir with `winetricks.verb`. |
| `app_drive`, `unix_drive` | Drive letters for `Applications/` and `Unix/`. |
| `home_bind` | Host path bound to `/Windows/User` inside `run`. |
| `[bridges]` | `alias = "hostpath"`, mounted at `Unix/<alias>`. |
| `[mounts]` | `alias = "hostpath"`, bound at `Support/Prefixes/Mounts/<prefix>/<alias>` — a bridge scoped to one prefix, so a drive letter can point at something inside the pool. |
| `[dosdevices]` | `e = "Support/Prefixes/Mounts/<prefix>/<alias>"`: a drive letter or `com1`..`lpt9` naming a **pool** path. `c:` and `z:` are Wine's, and letters used by `app_drive`/`unix_drive` are refused. |
| `[[apps]]` | `name`, `path`, `exe`, optional `program_files = true`. |
| `[[appdata]]` | `app`, plus any of `local`, `roaming`, `program_data`. |

Validation rejects unknown keys, a missing `runner`, a bad `arch`, non-boolean
`program_files`, absolute or `..`-bearing AppData paths, non-absolute bridges, and
names containing `|`, tab or newline — the characters a flattened form cannot
represent. Unknown keys are an error rather than ignored, so a manifest written
for a newer Cellar fails loudly instead of silently losing a field.

### Drives point inside the pool, not outside it

A `[dosdevices]` entry is a **pool** path, never a host path — validation refuses
an absolute one and says what to do instead. A host directory is declared once as
a `[mounts]` entry, which `compose` materialises as
`Support/Prefixes/Mounts/<prefix>/<alias>` and which `run` binds at that same path
inside the sandbox. The letter then points at the pool, so it resolves identically
inside a session, outside one, and after `--rebuild`. Two things this avoids: a
drive that dangles under `run` because the sandbox only binds what the manifest
declares, and a manifest that quietly exposes `/` as `d:`.

## Externalisation: symlink or hardlink, never both by accident

Two different mechanisms, used for two different things:

1. **Move out + symlink** for app binaries and AppData — path-preserving
   redirection. `C:\Program Files\<app>` stays valid, so registry paths hold.
2. **Hardlinks** for immutable library files — no symlinks, every path stays a
   real file.

The split is the same one macOS makes when it shares frameworks once and relies
on copy-on-write clones for duplication, and that GNUstep makes with shared
libraries plus per-user `Defaults`. Cellar uses symlinks for the shared-but-
mutable and hardlinks for the immutable, because ext-family filesystems have no
`clonefile`: "same inode, many paths" is the only dedupe primitive available.

Hardlink semantics that must be understood to use `sync` responsibly:

- A hardlink shares the inode. An installer that writes **in place** changes
  every linked prefix.
- An installer that **replaces** the file (write temp + rename) leaves the other
  links on the old content. This is the usual behaviour.
- Residual risk: patchers and self-updaters that write in place. Re-run `sync`
  after an update to re-dedupe paths that still match.

## Application registry fragments

One directory per app, and the only place that app's registry state lives between
sessions:

```text
Support/Applications/Registries/<app>/
├── System.reg     HKLM, relative to REGISTRY\Machine
└── User.reg       HKCU, relative to REGISTRY\User\<SID>
```

Two files because a Wine `.reg` is scope-fixed: no single file can hold both
hives. The job is **state portability and lossless rebuilds** — most native
Windows apps keep licences, preferences, associations and COM registration in
`HKCU`/`HKLM`, and without fragments that state would be wiped by
`compose --rebuild` and trapped inside one prefix.

**Attribution is structural, not declared.** There are no ownership allowlists:
no `roots` file, no registry-scope field in the manifest, no `unclaimed.reg`
bucket. `run <prefix> <app>` opens one overlay session per *(prefix, app)* pair,
so when that session's `wineserver` exits, the delta between its upper layer and
the compose baseline *is* that app's state — by construction, because nothing
else ran in it.

**Filtering** drops only what Wine regenerates on every boot: `Volatile
Environment`, `Environment`, `Control Panel`, `Keyboard Layout`, `Software\Wine`,
host device enumerations, shell folders, host font lists. Measured: a boot that
touches 22 keys yields 16 ignored and 0 folded for a session that changed
nothing; a session that writes one value folds exactly one key.

**Merging is additive.** The delta is merged into the existing fragment; a key
re-added later updates only the values it carries. Replacing would silently drop
earlier state — that was a real bug in the first implementation, where a second
session wiped the first session's licence value.

**Seeding is additive too, and this one went wrong the other way.** `compose`
writes the fragment's keys into the prefix and prunes nothing. The first version
reused the same merge as `registry merge`, which makes the target *match* the
fragment inside the given root — so seeding a one-key fragment into a real
`user.reg` deleted 70 keys and 1582 values, and Wine then regenerated enough of
its own defaults that the prefix still booted and `verify` still passed. The loss
was invisible until an app looked for state it had written directly into the
prefix. `registry.Seed` is now a separate function, `registry merge --prune` is
the explicit destructive variant, and nothing in `compose` calls it.

A `--rebuild` still discards untracked prefix state, because rebuilding *is*
reprojection — so it has to be asked for. `compose` runs the drift check first and
refuses when a prefix holds state no fragment describes, unless `--force`; a
prefix without a compose stamp counts as undescribed, because Cellar cannot know
what a rebuild would cost there. This is the same measurement `cellar verify`
reports, so the number is visible long before the flag is reached.

Rules:

- Seeding happens in `compose`, for every app named in `[[apps]]` or
  `[[appdata]]`, and for a whole-prefix capture in
  `Support/Prefixes/Registries/<prefix>/` — the state a prefix had before it was
  described per app. `cellar capture` writes that capture; it records the delta
  against the core, so it describes a prefix without restating what `compose`
  installs. A rebuild is allowed when the core is trusted and drift is zero —
  fragments are how drift gets to zero, not a separate condition.
- `flock` per *(prefix, app)*: an app cannot race itself; different apps may run
  concurrently against one prefix.
- A crashed session leaves nothing to clean up: the upper layer lives on tmpfs
  and dies with its mount namespace. Uncommitted state is lost, deliberately.
- `sync` never touches `Registries/` or `Cache/`.

## Deduplication

`sync` groups files by device and size, hashes the candidates, then links
duplicates to a canonical inode. Only library-ish extensions and files above
`--min-size` (default 4 KiB) are considered. Default trees are `System`,
`Applications` and each prefix's `system32`/`syswow64`; `.NET`, `winsxs`, `Fonts`
and the rest of `windows/` are opt-in because they are the trees most likely to
be rewritten. Re-running a clean pool reports 0 groups.

**Exclusions matter more than the dedupe rule.** The extension-and-size
heuristic cannot tell an immutable library from a bootstrap source, and the
runtime is a bootstrap source.

### The incident this design is built around

Dedupe had linked `System/Wine/<version>/lib/wine/x86_64-windows/*.dll` into two
prefixes' `system32` (`nlink=3`). A launcher then started one of those prefixes
with a *different* Wine, whose `wine.inf` bootstrap refreshed `system32` in
place. 549 modules were written through the hardlinks, so the runtime ended up
holding another version's PE modules against its own `ntdll.so`. Every process
died in the loader before loading a single module — including `wine reg`, which
is why registry edits had to be done offline. Repair meant re-extracting the
runtime tree with the links broken.

Two changes came out of it, and both are pinned by tests:

1. **`sync` prunes `*/lib/wine`, `*/lib32/wine`, `*/lib64/wine`.** Those files
   are what Wine copies builtins from when it boots a prefix, so linking them
   into a prefix turns any later wine run into a rewrite of the runtime.
2. **A session cannot write through a hardlink at all** — copy-up means a write
   to a lower-layer file creates a new inode in the session's upper layer. The
   coupling that made the incident destructive is structurally gone, not just
   avoided by configuration.

Read-only component trees (`chmod -R a-w`) are skipped outright rather than
warned about once per file: a hardlink into them is impossible, so a warning
would be noise.

Caveat that remains: `System` is read-only inside `run`, but a prefix can hold a
hardlink to a `System` inode, and writing through that path outside `run` would
mutate the shared inode. Keep components read-only and re-promote deliberately.

## Session runtime: tmpfs overlay, folded at exit

`run` makes the prefix a projection: a read-only lower layer, a per-app session
upper on a **capped tmpfs inside the session's own mount namespace**, folded and
discarded at exit. This is the Windows Sandbox compromise — `WCIFS` layer
semantics for the file view, `NTUSER.MAN` semantics for the hive. Scratch never
hits the SSD, and uncommitted changes drop on a hard kill exactly as they would
inside Windows Sandbox.

```text
S = /run/user/<uid>/cellar/<prefix>/<app>        tmpfs mountpoint
compose: seed fragments
         cp hives -> Prefixes/Baselines/<prefix>/{system,user}.reg   (today: Cache/Base/)
         symlink windows/temp + AppData/Local/Temp -> Support/Cache/Temp/<prefix>/

run (one namespace does all of it):
  unshare -rm sh -c '
    mount -t tmpfs -o size=$RAM tmpfs $S
    mount -t overlay -o lowerdir=<prefix>,upperdir=$S/upper,workdir=$S/work $S/mnt
    bwrap ... --bind $S/mnt <prefix>
            inner: wine <app> ; wineserver -w ; sleep 3
    registry absorb --base Base/<prefix>.<hive> --current $S/upper/<hive>
                    --fragment Registries/<app>/<Hive>.reg     # still in tmpfs
    umount $S/mnt'                                             # tmpfs dies with the ns
```

Verified on the reference host: unprivileged `unshare -rm` + overlay works
without `fuse-overlayfs`; the tmpfs cap is honoured; a write to a lower-layer
file copies up and leaves the lower pristine; prefix hives are **byte-identical**
after a session; the session tmpfs is gone after exit, reclaimed by the kernel
with the namespace.

Constraints, each learned the hard way:

- **The fold must run inside the namespace**, after `bwrap` exits and before the
  subshell does. A tmpfs mounted in a child mount namespace is invisible to the
  parent — the parent cannot even see the mount.
- **`run` cannot `exec`.** It forks, and the sandbox waits for `wineserver` to
  exit by itself (`wineserver -w`, then a short sleep): the hives reach disk only
  at server exit, and `bwrap --die-with-parent` would otherwise kill the server
  mid-session.
- **`Temp` never lives in the upper.** `compose` symlinks `windows/temp` and
  `AppData/Local/Temp` into `Support/Cache/Temp/<prefix>/` in the *lower* layer,
  so a multi-gigabyte installer writes to disk and the session tmpfs stays small.
  `CELLAR_SESSION_RAM` raises the cap for unusual sessions; the value is
  validated as `^[0-9]+[kKmMgG]?$` because it is interpolated into a mount option
  and `256M,suid` must be an error, not a mount.
- **One session per (prefix, app)**, guarded by a `flock`, so an app cannot race
  itself while different apps run concurrently against one prefix.
- **Hard crash = uncommitted diffs dropped.** A killed session takes its tmpfs
  with it; nothing is recovered and no stale scratch remains. That is the chosen
  trade, and the reason there is no session-recovery command.
- **A failed tmpfs or overlay mount aborts the run** rather than degrading to a
  direct launch. `--no-overlay` exists for debugging and is explicitly *not*
  stateless.

The invariant, stated exactly: *prefixes launched through `run` are
byte-identical to what `compose` produced*. Anything that bypasses `run` — a
launcher that manages its own container, an absolute-path wine call — is outside
it, which is why `verify` checks the invariants rather than assuming them.

## Output contract

- **stdout carries data**, stderr carries diagnostics: `status` tables and
  records, `registry` dumps, `run -n` plans.
- **`registry -` reads stdin** and dies quietly on `SIGPIPE`, so it composes in a
  pipeline like any filter: `registry canon - < system.reg | ...`.
- **`--porcelain`** prints records, not a table: one line per item, tab
  separated, no header, no padding, sizes in bytes. Field order is part of the
  interface.
- **Dry runs are the default** for anything destructive, and a dry run prints the
  exact command lines it would have executed — including the `bwrap` and
  `unshare` argv. A plan that cannot be rendered is a plan nobody can audit.

## Testing stance

- Tests never touch a real pool: they build one in a temporary directory, point
  `WIN_ROOT` and `HOME` at it, and assert the real manifests are unchanged.
- No Wine, no network, no root. The parts that decide **what** to do — manifests,
  the registry algebra, dedupe selection, verification — are covered. The parts
  that **launch** Wine are exercised by hand against a real pool, because faking
  them proves nothing.
- Failures that cost a day get a test: the runtime-prune rule and the
  non-additive fragment merge are both pinned, and both were confirmed by
  removing the fix and watching the suite fail.

## Known risks and open questions

- Hardlink update coupling (§ Deduplication): re-run `sync` after updates.
- Shared AppData is keyed by app name. Prefixes that need independent state use
  `--namespace`.
- Shared app payloads share an update/uninstall lifecycle across prefixes. If two
  prefixes need different versions, keep separate copies.
- Two prefixes using the same app fragment concurrently: last fold wins. A
  3-way merge is the intended fix.
- Purge semantics on uninstall: which fragments to drop.
- A session starts from the compose baseline, so it does not see another app's
  freshly folded state without `compose --refresh`.
- Auto-raising `CELLAR_SESSION_RAM` for installer sessions, and a `gc` for
  `Support/Cache/Temp/<prefix>`, are both unimplemented.
- Isolation is a filesystem property. Nothing here protects against a hostile
  app, a hostile manifest, or a wine bug.

## Future work

- **Lua as the public API.** The stable surface should be `require("cellar")`,
  not Go packages — which is why the Go packages are all `internal/`. Capability-
  restricted (`io`, `os` and `load` never opened), deadline-bounded, and it does
  not change the rule that scripts produce plans and the core applies them.
- **`verify --porcelain`**, so the same records feed a CI job.
- Distinct exit codes for session-setup failures. The prototype uses 111 for
  a failed tmpfs mount and 112 for a failed overlay mount; here both surface
  as plain errors and exit 1.
