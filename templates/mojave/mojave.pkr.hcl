# The Mojave template: macOS 10.14.6 from Apple's own catalogue, by the
# plugin's mojave-* data sources. It is the Mavericks template's twin, and
# every reason written at the top of templates/mavericks/mavericks.pkr.hcl
# -- no Apple bytes, no boot_command, drives in qemuargs, the vars file,
# paths through ${path.root}, the box's Vagrantfile, the checked-in Vagrant
# key, a custom key -- holds here the same way. What differs
# (docs/decisions/0047, 0049):
#
# THE INSTALLER IS ASSEMBLED IN THE GUEST. mojave-installer fetches
# Apple's 10.14.6 installer files from its catalogue; mojave-media puts
# them on the boot media, and the media's hook assembles "Install macOS
# Mojave.app" onto the stage disk, an empty HFS+ disk attached with
# snapshot=on, then runs its startosinstall onto the target. The stage's
# writes go to QEMU's temporary overlay, and the cached image stays empty.
#
# THE SMC. 10.14's AppleSMC wants an SMC that answers with Apple's key:
# without isa-applesmc the installer's kernel stalls in kextd on
# AppleACPICPU (MEASURED 2026-11-29). The key is a literal, committed
# with the owner's OK (2026-11-29); it is the device's documented
# argument, as in QEMU's own docs, not Apple software.
#
# THE CPU. 10.14 needs SSE4.2 and POPCNT; the cpu default carries both,
# and the mojave build refuses a KVM host without them (hostcheck).
#
# NO OPENSSH VARIABLE. The family's OpenSSH is built for 10.9; the guest
# keeps Apple's OpenSSH 7.9.

packer {
  required_plugins {
    macosx = {
      source  = "github.com/mavergreen/macosx"
      version = "~> 0.20261105.1"
    }
    qemu = {
      source  = "github.com/hashicorp/qemu"
      version = "~> 1"
    }
    vagrant = {
      source  = "github.com/hashicorp/vagrant"
      version = "~> 1"
    }
  }
}

# The owner-only directory the QMP socket is made in, beside the output directory (not in it: the box is
# made from that directory). Deterministic, so that every run of the data source (`packer build`, and `packer validate
# -evaluate-datasources`; not plain validate or inspect, measured) finds it again; a failed build keeps it
# beside the output directory (docs/decisions/0040).
data "macosx-qmp-dir" "qmp" {
  dir = "output-mojave-qmp"
}

data "macosx-mojave-installer" "dl" {}

data "macosx-mojave-firmware" "fw" {
  smbios = var.smbios
  debug  = var.debug
}

data "macosx-mojave-media" "media" {
  installer      = data.macosx-mojave-installer.dl.path
  user           = var.user
  authorized_key = var.authorized_key
  updates        = var.updates
}

locals {
  # The build's guest's host UUID: a fresh one per build (Packer
  # evaluates a local once), passed as QEMU's -uuid below, which OpenCore
  # makes the guest's system-id (SystemUUID OEM). The guest has it before
  # its first daemon asks, and no two builds share one
  # (docs/decisions/0024).
  build_uuid = uuidv4()
  # And its NIC's address, derived from that UUID by the box Vagrantfiles'
  # rule (lib/common.sh's derived_mac): 52:54:00, then three bytes of its
  # SHA-256, skipping a leading "1234" (twice at most here; a third has a
  # chance of 2^-48), so never 52:54:00:12:34:xx, QEMU's one default.
  build_uuid_sha = sha256(local.build_uuid)
  build_mac_at   = substr(local.build_uuid_sha, 0, 4) == "1234" ? (substr(local.build_uuid_sha, 6, 4) == "1234" ? 12 : 6) : 0
  build_mac      = format("52:54:00:%s:%s:%s", substr(local.build_uuid_sha, local.build_mac_at, 2), substr(local.build_uuid_sha, local.build_mac_at + 2, 2), substr(local.build_uuid_sha, local.build_mac_at + 4, 2))

  # The qemu builder's output directory, relative to the working
  # directory. The box's rendered Vagrantfile is downloaded into it.
  output_directory = "output-mojave"

  # The install's own logs, as the installer writes them: the media's
  # autoinstall hook follows them to the guest's first serial port, and
  # QEMU writes that port here, beside the output directory and not in it,
  # because Packer deletes the output directory when a build fails -- and a
  # failed install is the build whose logs matter (docs/decisions/0027).
  # Each build's QEMU starts it afresh.
  install_log = "${local.output_directory}-install.log"

  # The box's own Vagrantfile, rendered with this build's settings.
  # templatefile() resolves a relative path against the template's own
  # directory already (Packer's basedir, which is also path.root), so
  # the name goes in bare: "${path.root}/..." would join a relative
  # path.root twice (MEASURED, as this directory was then named: `packer validate template/` looked for
  # template/template/box.Vagrantfile.pkrtpl).
  box_vagrantfile = templatefile("box.Vagrantfile.pkrtpl", {
    user        = var.user
    updates     = var.updates
    cpu         = var.cpu
    memory      = var.memory
    cpus        = var.cpus
    nic         = var.nic
    accelerator = var.accelerator

    # The instruction-set levels the box's GUEST_MACOSX_CPU_ISA offers: 10.9's
    # lines (docs/decisions/0009, "The instruction-set levels"), with none
    # given POPCNT; measured on 10.9, REASONED on 10.14, where no box has
    # booted avx or avx2 yet. They leave out x2apic and tsc-deadline,
    # which TCG cannot give, so one line serves every accelerator.
    cpu_none = "Penryn,vendor=GenuineIntel,+ssse3,+sse4.1,+sse4.2,+popcnt"
    cpu_avx  = "SandyBridge,vendor=GenuineIntel,-x2apic,-tsc-deadline,enforce"
    cpu_avx2 = "IvyBridge,vendor=GenuineIntel,-x2apic,-tsc-deadline,+avx2,+fma,+bmi1,+bmi2,+movbe,+abm,enforce"
  })

  # Where box_vagrantfile passes through the guest on its way to the
  # output directory.
  box_vagrantfile_guest = "/tmp/mojave-box.Vagrantfile"

  effective_ssh_private_key_file = (
    var.ssh_private_key_file != ""
    ? var.ssh_private_key_file
    : (
      var.authorized_key == ""
      ? "${path.root}/vagrant-standard-insecure-first-boot-only.key.rsa"
      : file("authorized_key is set: ssh_private_key_file must be set too, naming the private key that matches it")
    )
  )

  # The build's window. The qemu builder ignores display when headless
  # is true, so a display set with headless left true is refused here,
  # naming both, rather than dropped. headless and display are two
  # variables, so the check is a local (A CUSTOM KEY, above, says why),
  # and file() is used only for its error text.
  display = (
    var.headless && var.display != ""
    ? file("display is set: headless must be false too, or the build has no window to show it in")
    : var.display
  )
}

source "qemu" "mojave" {
  iso_url      = data.macosx-mojave-media.media.path
  iso_checksum = "none"
  disk_image   = false
  disk_size    = var.disk_size
  format       = "qcow2"

  output_directory = local.output_directory
  vm_name          = "mojave.qcow2"

  accelerator  = var.accelerator
  machine_type = "q35,vmport=off"
  cpu_model    = var.cpu
  memory       = var.memory
  cpus         = var.cpus
  net_device   = var.nic
  headless     = var.headless
  display      = local.display
  boot_wait    = "0s"

  efi_boot          = true
  efi_firmware_code = data.macosx-mojave-firmware.fw.ovmf_code
  efi_firmware_vars = data.macosx-mojave-firmware.fw.ovmf_vars

  communicator         = "ssh"
  ssh_username         = var.user
  ssh_private_key_file = local.effective_ssh_private_key_file
  ssh_timeout          = var.install_timeout
  # A failure before the hook hands off to startosinstall (the app's
  # assembly, the erase) ends the build within a minute or two, not at
  # install_timeout; one in startosinstall's own install, after its reboot,
  # waits out install_timeout, since no hook of ours runs there
  # (docs/decisions/0049). The hook then answers SSH with a
  # disconnect saying the install failed and where its log is, and Packer's
  # qemu builder, which does not notice QEMU or the guest doing anything
  # else while it waits for SSH, counts it as a refused login and ends the
  # build after this many, with the guest's words in its error
  # (docs/decisions/0028). A good build's guest turns SSH on only once its
  # key is in place, so it refuses none.
  ssh_handshake_attempts = 10

  # The guest's own helper, never a bare `shutdown`: launchd waits out a
  # job's 20 s exit timeout, and the shutdown monitor files a .shutdownStall
  # report into the image, when loginwindow's ManagedClient still holds a
  # DiskArbitration session or UserEventAgent still has a preference to
  # write. /usr/local/sbin/guest-macosx-shutdown (assets/guest/firstboot.sh) stops
  # both, UserEventAgent while cfprefsd still runs (docs/decisions/0019).
  shutdown_command = "sudo /usr/local/sbin/guest-macosx-shutdown -h"

  qemuargs = [
    ["-uuid", local.build_uuid],
    # A QMP socket, for a build that stalls: bin/gate-build-evidence.sh qmp asks the live QEMU what it
    # thinks before it is stopped. QEMU makes it with the umask's mode and a QMP client controls the VM,
    # so it is made inside the owner-only directory the qmp-dir data source makes beside the output
    # directory (docs/decisions/0040). It adds no guest device (TestTheBuildOpensAQMPSocket).
    ["-qmp", "unix:${data.macosx-qmp-dir.qmp.socket},server,nowait"],
    ["-drive", "if=pflash,format=raw,unit=0,readonly=on,file=${data.macosx-mojave-firmware.fw.ovmf_code}"],
    ["-drive", "if=pflash,format=raw,unit=1,file={{ .OutputDir }}/efivars.fd"],
    # detect-zeroes: the zero-fill provisioner's zeros become holes, not 50 GB of stored zeros
    # (TestTheTargetDriveStoresZerosAsHoles).
    ["-drive", "id=target,if=none,format=qcow2,detect-zeroes=unmap,discard=unmap,file={{ .OutputDir }}/{{ .Name }}"],
    ["-device", "ide-hd,bus=ide.0,drive=target"],
    ["-drive", "id=installer,if=none,format=raw,snapshot=on,file=${data.macosx-mojave-media.media.path}"],
    ["-device", "ide-hd,bus=ide.1,drive=installer"],
    # The stage disk, where the media's hook assembles the installer app:
    # snapshot=on, so its writes are this run's alone and the cached image
    # stays empty for the next build.
    ["-drive", "id=stage,if=none,format=raw,snapshot=on,file=${data.macosx-mojave-media.media.stage_path}"],
    ["-device", "ide-hd,bus=ide.2,drive=stage"],
    # OpenCore's disk is a virtio-blk disk: OVMF drives it and boots it
    # first (bootindex), and neither 10.6 nor 10.9 has a virtio driver, so
    # the guest never sees it; 10.14 has none either (REASONED: Apple's
    # VirtIO driver arrived with macOS 11). On AHCI, 10.6's DiskArbitration called it
    # unreadable at every desktop login (docs/decisions/0035).
    ["-drive", "id=opencore,if=none,format=raw,snapshot=on,file=${data.macosx-mojave-firmware.fw.opencore_image}"],
    ["-device", "virtio-blk-pci,drive=opencore,bootindex=0,bus=pcie.0,addr=0x10"],
    # restrict=on: the guest reaches nothing off-link for the whole build,
    # installer included, and the communicator's forward still works.
    # Without it Apple's own jobs fetched from Apple mid-build -- 10.9's
    # first-run Software Update scan, apsd's device activation, ocspd's
    # revocation checks for kextcache's kext signatures -- and the image
    # kept what they fetched (docs/decisions/0034,
    # TestTheBuildsGuestReachesNothingOffLink).
    ["-netdev", "user,id=net0,restrict=on,hostfwd=tcp:127.0.0.1:{{ .SSHHostPort }}-:22"],
    # The PCI NICs need no bus.
    ["-device", "${var.nic},netdev=net0,mac=${local.build_mac}"],
    # USB carries the keyboard and pointer alone: an EHCI controller of its
    # own, no UHCI companions and no XHCI, the same on both releases. QEMU's
    # usb-kbd and usb-tablet are high-speed devices, so they attach to EHCI
    # with no companion; 10.9's and 10.6's AppleUSBEHCI drive them, and
    # neither release loads AppleUSBUHCI, the driver that wedged 10.6.0's
    # installs (docs/decisions/0014). EHCI sits at the ICH9's own USB slot,
    # 0x1d.0, which avoids a measured stall: in the first free slot it shared
    # the NIC's interrupt line, and 10.6.0's installer spun in the NIC's
    # interrupt filter (MEASURED; why 10.6.0's EHCI never serviced its own
    # interrupt there is not established). That no device a launcher adds
    # shares 0x1d's line is REASONED from q35's routing, and the shape test
    # refuses any device in slots 0x19-0x1f but EHCI.
    # A tablet, not a mouse: it points without a grab (docs/decisions/0035).
    ["-device", "ich9-usb-ehci1,id=ehci,bus=pcie.0,addr=0x1d.0"],
    ["-device", "usb-kbd,bus=ehci.0"],
    ["-device", "usb-tablet,bus=ehci.0"],
    ["-device", "VGA,vgamem_mb=64"],
    # 10.14's SMC (THE SMC, above).
    ["-device", "isa-applesmc,osk=ourhardworkbythesewordsguardedpleasedontsteal(c)AppleComputerInc"],
    ["-serial", "file:${local.install_log}"],
  ]
}

build {
  sources = ["source.qemu.mojave"]

  provisioner "shell" {
    script          = "${path.root}/firstboot-wait.sh"
    execute_command = "chmod +x {{ .Path }}; {{ .Vars }} sh {{ .Path }}"
  }

  # verify.sh judges the guest, and fails the build -- before a broken
  # guest becomes a box -- unless it is 10.14.6 on the build its updates
  # give, its first boot finished, passwordless sudo works and the Setup
  # Assistant keys are written. UPDATES tells it which updates to expect.
  provisioner "shell" {
    script           = "${path.root}/verify.sh"
    environment_vars = ["UPDATES=${var.updates}"]
    execute_command  = "chmod +x {{ .Path }}; {{ .Vars }} sh {{ .Path }}"
  }

  # The box's Vagrantfile, made a file in the output directory, where
  # the vagrant post-processor reads it: up to the guest, back down, and
  # the guest's copy removed.
  provisioner "file" {
    content     = local.box_vagrantfile
    destination = local.box_vagrantfile_guest
  }

  provisioner "file" {
    direction   = "download"
    source      = local.box_vagrantfile_guest
    destination = "${local.output_directory}/Vagrantfile"
  }

  provisioner "shell" {
    inline          = ["rm -f ${local.box_vagrantfile_guest}"]
    execute_command = "chmod +x {{ .Path }}; {{ .Vars }} sh {{ .Path }}"
  }

  # Zeroed free space compresses away, as templates/mavericks/ measured.
  # APFS has no `diskutil secureErase freespace` (REASONED: Apple dropped
  # it for APFS in 10.13), so a file of zeros fills the free space and is
  # removed; dd stops at the full disk, which is the point. The target
  # drive's detect-zeroes=unmap keeps the zeros out of the qcow2. Last,
  # because nothing after it writes to the disk.
  provisioner "shell" {
    inline          = ["sudo dd if=/dev/zero of=/private/var/tmp/guest-macosx-zeros bs=1m 2>/dev/null; sudo rm -f /private/var/tmp/guest-macosx-zeros; sync"]
    execute_command = "chmod +x {{ .Path }}; {{ .Vars }} sh {{ .Path }}"
  }

  # THE BOX. Packer's stock vagrant post-processor already makes a
  # libvirt-provider box from a qemu build (its builtins map sends
  # BuilderId "transcend.qemu" to provider name "libvirt"); no custom
  # box post-processor is needed (docs/decisions/0013). `include`
  # copies the firmware data source's own output files into the box
  # (their basenames are already OVMF_CODE.fd, OVMF_VARS.fd and
  # opencore.img -- what box.Vagrantfile.pkrtpl expects beside itself),
  # and vagrantfile_template supplies the Vagrantfile the box carries:
  # the one the provisioners above rendered into the output directory,
  # which exists only once the build has run (hence
  # vagrantfile_template_generated).
  # vagrant-qemu 0.6.3 reads the target disk's path out of the box's own
  # metadata.json (its "disks" array, which the libvirt provider writes
  # unconditionally), so the box's Vagrantfile never has to name the
  # disk file itself.
  post-processor "vagrant" {
    output = "output/mojave-10.14.6-{{ .Provider }}.box"
    include = [
      data.macosx-mojave-firmware.fw.ovmf_code,
      data.macosx-mojave-firmware.fw.ovmf_vars,
      data.macosx-mojave-firmware.fw.opencore_image,
    ]
    vagrantfile_template           = "${local.output_directory}/Vagrantfile"
    vagrantfile_template_generated = true
  }

  post-processor "manifest" {}
}
