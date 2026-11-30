# The commands each environment the payload runs in has

Read on 2026-10-17 from Apple's own images, without booting them, by
listing every entry directly under `/bin`, `/sbin`, `/usr/bin` and
`/usr/sbin` (and, for an installed system, `/usr/libexec`). Symlinks are
included as names. Each file is one path per line, sorted (`LC_ALL=C`).

| File | The environment | Read from |
|---|---|---|
| `snowleopard-installer.txt` | 10.6's install DVD, which the installer boots and runs `rc.cdrom.local` (autoinstall.sh) and postinstall in | the retail DVD's HFS+ volume, the `snowleopard-installer` data source's `snowleopard.hfs` (10A432), listed with `7z l -thfs -slt` |
| `mavericks-installer.txt` | 10.9's "OS X Base System", the installer environment of the media `mavericks-media` builds | a built `installer-media.img`'s HFS+ partition (GPT, at 1 MiB), exposed read-only with `qemu-storage-daemon`'s FUSE export (no root) and listed with `7z l -thfs -slt` |
| `snowleopard-installed.txt` | 10.6.0 as installed, before any update: what firstboot.sh's first boot has | the payloads of the DVD's `BaseSystem.pkg`, `Essentials.pkg`, `BSD.pkg` and `AdditionalEssentials.pkg` (`7z x -txar ... Payload`, gzip'd cpio, `cpio -it`) |
| `snowleopard-updated.txt` | what 10.6's updates add to 10.6.0's: firstboot.sh installs them, and runs `XProtectUpdaterInit` only after 2013-004, behind a test that it is there (`docs/decisions/0045`) | read on 2026-11-06 from the payloads of 10.6.8's combo (`MacOSXUpdCombo10.6.8.pkg`, its `Part0` to `Part12`, `SUBaseSystemCombo10.6.8.pkg`) and `SecUpd2013-004.pkg` (`7z x -txar`, gzip'd cpio, `cpio -it`), less the entries `snowleopard-installed.txt` has |
| `mavericks-installed.txt` | 10.9.5 as installed | the same from InstallESD.dmg's `Packages/`: `BaseSystemBinaries.pkg`, `Essentials.pkg`, `BSD.pkg`, `AdditionalEssentials.pkg` (bzip2'd cpio) |
| `mojave-installer.txt` | 10.14.6's "macOS Base System", which `mojave-media` boots and runs `rc.cdrom.local` (the mojave autoinstall.sh) in | read on 2026-11-29 from Apple's 10.14.6 `BaseSystem.dmg` (`dmg2img`, its HFS+ partition, `7z l -thfs -slt`) |
| `mojave-installed.txt` | 10.14.6 as installed, where postinstall (at the installed system's first boot) and firstboot.sh run | read on 2026-11-29 from InstallESD.dmg's `Packages/Core.pkg`, which carries the whole OS from 10.13 on (its `Payload`, pbzx-compressed cpio, decoded and listed with `cpio -it`) |

10.9's and 10.6's installed lists are bounded by those four packages: the ones every
install takes, and the ones that put anything in those directories that
the payload could run. The other packages on each medium are printer
drivers, languages, fonts, X11 and applications.

`environment_test.go` holds the payload's scripts to them: postinstall is
run, as each release's media builds it, with PATH holding only its
installer's commands; autoinstall.sh, postinstall and firstboot.sh (with
the scripts it writes) are read for every command they run
(`commandwords_test.go`), which must be in their environment's list.

`absent-on-host.sh` stands in, in that run, for a listed command the host
running the tests lacks.

The other files here are the tests' own: `absent-on-host.sh` (above);
`diskutil-table.sh`, the stand-in diskutil autoinstall.sh's dry runs
under each installer's list use; `reader-plant.sh` and
`unreadable-plant.sh`, never run, the command reader's plants: what it
must read, and what it must refuse, naming the line.
