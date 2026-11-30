package firmware

// Release is one Mac OS X release's boot stack: the config.plist its
// EFI image carries, its default SMBIOS model, the models there is
// evidence for, and the decision record that holds that evidence. The
// OVMF and OpenCore builds are the same for every release.
type Release struct {
	Name          string // as data sources and listings name it: "mavericks"
	Version       string // as a person names it: "10.9"
	ConfigPlist   string // embedded path
	DefaultSMBIOS string
	Models        []SMBIOSModel
	Decision      string // where the models' evidence is recorded
}

// Mavericks is 10.9's boot stack, the plugin's first.
var Mavericks = Release{
	Name:          "mavericks",
	Version:       "10.9",
	ConfigPlist:   "assets/firmware/config.plist",
	DefaultSMBIOS: DefaultSMBIOS,
	Models:        SMBIOSModels,
	Decision:      "docs/decisions/0010",
}

// SnowLeopard is 10.6's: Mavericks' config.plist with RebuildAppleMemoryMap
// on (assets/firmware/README.md) and models from before 10.6.0's August
// 2009 release, since a retail disc has no drivers for later Macs.
var SnowLeopard = Release{
	Name:          "snowleopard",
	Version:       "10.6",
	ConfigPlist:   "assets/firmware/snowleopard/config.plist",
	DefaultSMBIOS: "iMac9,1",
	Models:        SnowLeopardModels,
	Decision:      "docs/decisions/0014",
}

// SnowLeopardModels is 10.6's tested-options table.
var SnowLeopardModels = []SMBIOSModel{
	{"iMac9,1", "VERIFIED", `The default. MEASURED 2026-10-04 on pet-power-plant (i7-8700B, KVM): the 10.6.0 retail installer (10A432) booted with this model under OpenCore 1.0.7 once RebuildAppleMemoryMap was on, installed unattended, rebooted into the installed system, ran the first-boot payload and answered SSH. An early-2009 Core 2 iMac, which a Penryn guest CPU matches, and which shipped before 10.6.0, so the retail disc carries its drivers.`},
	{"Macmini3,1", "NOT-TESTED", `The fallback, if iMac9,1 ever stops working: an early-2009 Core 2 Mac mini, also older than 10.6.0. Nothing has been installed with it.`},
}

// Mojave is 10.14's: Mavericks' config.plist with APFS scanned and
// jump-started and Lilu and VirtualSMC left out, since QEMU's isa-applesmc
// is 10.14's SMC (assets/firmware/README.md; all MEASURED 2026-11-29).
// The default model is 10.9's, which 10.14.6 supports.
var Mojave = Release{
	Name:          "mojave",
	Version:       "10.14",
	ConfigPlist:   "assets/firmware/mojave/config.plist",
	DefaultSMBIOS: "iMac14,2",
	Models:        MojaveModels,
	Decision:      "docs/decisions/0047",
}

// MojaveModels is 10.14's tested-options table.
var MojaveModels = []SMBIOSModel{
	{"iMac14,2", "VERIFIED", `The default, as 10.9's. MEASURED 2026-11-29 on minty (i7, KVM, QEMU 8.2.2): 10.14.6's catalogue installer (18G103) installed with this model, offline and unattended, booted the installed system, ran an unsigned first-boot package, took Security Update 2021-005 to 18G9323, and booted again without Lilu or VirtualSMC. A late-2013 iMac, which 10.14 supports and its installer's distribution lists by board ID.`},
}
