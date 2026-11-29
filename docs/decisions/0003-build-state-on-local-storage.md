# 0003 — What the build downloads and makes lives in Packer's cache, on local storage

Date: 2026-09-17
Status: accepted; amended 2026-11-28 (a cache_dir too long for the
firmware build no longer refuses it: the build goes to a per-user
workspace)

## Context

On the primary host (`docs/host-profile.md` §1) the repository is not on
local disk. `~/Documents/trees` is an NFSv3 mount from `ap-juicer`, while
`/` and `/home` are btrfs on the local NVMe.

MEASURED 2026-09-17 on the primary host: NFS bulk transfer runs at
60 MB/s against 567 MB/s local, a 9.4x gap; creating a file takes 18 ms
over NFS against 0.06 ms locally, a 156x gap. MEASURED 2026-09-21 from
both ends of the same export: `ap-juicer`, which serves it, creates a file
in its local ZFS copy in 0.39 ms, against 10–15 ms for the same files over
NFS on the two client hosts. So the cost belongs to NFS, not to the
storage or the tree, and it is per operation more than per byte.

What the data sources handle is exactly the shape NFS punishes: Apple's
5.3 GB installer, several GB of raw conversions while the media is
assembled, and an EDK II build tree of many thousands of small files.

## Decision

Everything the data sources download, build or reuse lives under
`guest-macosx/` in **Packer's cache directory**: `PACKER_CACHE_DIR` when it is
set, otherwise `$XDG_CACHE_HOME/packer`, otherwise `~/.cache/packer`. Each
data source's `cache_dir` overrides it. Nothing is written into the
repository.

Under that directory:

| Path | What |
|---|---|
| `cache/<sha256>/<name>` | Downloads, content-addressed: a changed pin is a different file, and a cached file can always be re-verified against its own directory name. Shared by all three data sources, so Apple's installer is downloaded once |
| `installesd/`, `firmware/`, `media/` | Each data source's finished outputs, one directory per digest of the inputs that made it (`docs/decisions/0006`) |
| `firmware-build/` | The OpenCore and OVMF build tree, kept warm across builds, when its path is short enough (below) |
| `media-build/` | The media build's scratch: raw conversions and the image before it moves into `media/` |

## Reasoning

- **Speed.** A firmware build writes thousands of files; at 18 ms each over
  NFS against 0.06 ms locally, the tree's location decides the build's
  time.
- **Space.** MEASURED 2026-09-27 on the primary host: after one complete
  build the cache held 14 GB. It belongs where the space is, not beside the
  code.
- **The repository stays a repository.** It holds code, docs and pins,
  never Apple's bytes (`bin/no-apple-bytes.sh`, `docs/decisions/0007`).

## Consequences

- The default is local on every host this has run on. A host whose home
  directory is itself on NFS should point `PACKER_CACHE_DIR` at local
  storage.
- **The firmware workspace's path is an input and has a limit.** EDK II
  writes each module's debug-symbol path into the PE image it emits and
  refuses one over 255 bytes. MEASURED 2026-09-25 for this pin: the
  deepest paths below the EDK II tree are 130 bytes for OpenCore and 162
  for OVMF, so the workspace can be at most 96 bytes long for the
  OpenCore build and 64 for OVMF. With the default `cache_dir` and
  neither `PACKER_CACHE_DIR` nor `XDG_CACHE_HOME` set,
  `<home>/.cache/packer/guest-macosx/firmware-build` fits only a home
  directory of at most 22 bytes (`/home/` and a 16-byte user name).
  (Until 2026-10-17 the directory was `mavericks/`, three bytes shorter,
  which allowed 25; that rename is the only change.)
- *Amended 2026-11-28:* when `<cache_dir>/firmware-build` is too long,
  each release's firmware data source (`mavericks-firmware`,
  `snowleopard-firmware`) builds in `$TMPDIR/gmfw-<uid>` instead (else
  `/tmp/gmfw-<uid>`), and says so in Packer's log. It is that user's
  firmware workspace, kept warm between builds exactly as
  `<cache_dir>/firmware-build` is, and shared by all of that user's
  `cache_dir`s. Because `/tmp` is shared, the data source makes it mode
  0700 and uses an existing one only if it is a real directory, not a
  symlink, owned by the user, mode 0700; anything else is refused, naming
  it. Those checks hold only in a directory where no one else can rename
  or replace `gmfw-<uid>` once checked, so a base is used only if it is
  owned by root or the user and is sticky, as `/tmp` is, or writable by
  its owner alone; any other `TMPDIR` is passed over for `/tmp`, and named
  with its reason if nothing is left. It is locked for the whole build,
  as `cache_dir` is, so two builds of one user refuse rather than share
  it. Downloads and the finished
  outputs stay in `cache_dir`, and the digest of an entry does not depend
  on where it was built. Since the path is fixed, a rebuild of the same
  pins gives the same bytes there (`docs/decisions/0004`), though not the
  same bytes as a build in another workspace. Only when no base is both
  safe and short enough does the data source refuse, before it fetches
  anything, naming itself and every place it tried, with why.
  The OS cleans its temp directories by age, a file at a time (macOS
  after 3 days unaccessed, systemd-tmpfiles commonly 10), which could
  leave a warm tree whose markers say it is complete with files missing
  under them. So each build there sets every file's access time to now,
  and a workspace unused for more than two days starts cold: it is
  emptied, but for its lock and the lock's own bookkeeping, before the
  build. If a build there fails
  oddly all the same, removing `gmfw-<uid>` is the fix. Until then a
  long `cache_dir` was refused outright, so a consumer keeping Packer's
  cache a few directories deeper than the default put every user with a
  longer name out of reach.
- The qemu builder's own outputs (`output-mavericks/`, `output/`) are
  written relative to wherever `packer` runs, as usual for Packer, so the
  finished disk lands wherever the build was started. Nobody has measured
  what an NFS working directory costs the install.
- On btrfs, copy-on-write fragments a qcow2 that is written in place;
  `chattr +C` on the directory before anything is written avoids it
  (REASONED; the plugin sets no file attributes).
