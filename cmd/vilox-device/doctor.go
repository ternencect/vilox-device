package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"

	"github.com/vilox-io/vilox-device/errs"
	"github.com/vilox-io/vilox-device/mcp"
	"github.com/vilox-io/vilox-device/providers"
)

// doctor checks that the installed payload is complete and that each
// platform's host toolchain resolves. It reports presence only: no tool
// executes, no device is contacted, and the report carries booleans, tool
// names, payload-relative paths and public error codes, never resolved
// absolute paths or signing material.
func doctor(payload, installedVersion string) error {
	report := map[string]any{
		"version":          mcp.Version,
		"installedVersion": installedVersion,
		"limits": []string{
			"doctor checks tool and payload presence only; no tool executes and no device is contacted",
			"signing checks only confirm the configuration loads; certificate validity and device trust are not verified",
			"tools resolve only from documented SDK locations and PATH; a tool installed elsewhere is reported missing",
		},
	}

	payloadOut, ready, _ := doctorPayloadCheck.run(payload)
	report["payload"] = payloadOut

	sections := map[string]any{}
	for _, spec := range doctorPlatforms {
		out, ok, flat := spec.check.run(payload)
		for name, present := range flat {
			report[name] = present
		}
		if spec.flatSigning != "" {
			signing := out["signing"].(map[string]any)
			report[spec.flatSigning] = signing["configured"]
		}
		sections[spec.name] = out
		ready = ready && ok
	}
	report["platforms"] = sections
	report["ready"] = ready
	return json.NewEncoder(os.Stdout).Encode(report)
}

var doctorPlatforms = []struct {
	name        string
	flatSigning string
	check       doctorCheck
}{
	{name: "android", check: doctorCheck{
		tools: []string{"adb"},
		files: []doctorFile{{path: "native/vilox-device.apk"}},
	}},
	{name: "harmony", flatSigning: "harmonySigningConfigured", check: doctorCheck{
		tools: []string{"hdc", "java"},
		files: []doctorFile{
			{path: "native/harmony/entry-default-unsigned.hap"},
			{path: "native/harmony/entry-ohosTest-unsigned.hap"},
			{path: "web/vilox-harmony.zip"},
		},
		signing: func() error {
			_, err := providers.LoadHarmonyExecutorSigningConfig()
			return err
		},
		signingHint: "Configure DevEco debug signing in ~/.vilox/harmony-runner-signing.json",
	}},
	{name: "ios", flatSigning: "iosSigningConfigured", check: doctorCheck{
		tools: []string{"xcrun", "xcodebuild"},
		files: []doctorFile{
			{path: "native/ios-simulator/vilox-simulator.xctestrun"},
			{path: "native/ios-physical/vilox-physical.xctestrun", kind: doctorOptionalFile},
			{path: "templates/ios/brand-runner.py"},
		},
		signing: func() error {
			_, err := providers.LoadIOSSigningConfig()
			return err
		},
		signingOptional: true,
		signingHint:     "For physical devices, configure a signing identity and provisioning profile in ~/.vilox/device-signing.json",
	}},
}

var doctorPayloadCheck = doctorCheck{
	files: []doctorFile{
		{path: "bin/vilox-device", kind: doctorExecutable},
		{path: "device-runtime.json"},
		{path: "native/", kind: doctorDirectory},
		{path: "templates/", kind: doctorDirectory},
		{path: "web/", kind: doctorDirectory},
	},
}

// releaseVersionShape is the same release-version pattern install.sh
// enforces on VILOX_DEVICE_VERSION and on resolved release tags.
var releaseVersionShape = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// payloadVersion reads the installed release version from the resolved
// binary path: <home>/versions/<version>/bin/vilox-device. A CLI running
// from anywhere else reports an empty version rather than a guess.
func payloadVersion(binary string) string {
	version := filepath.Base(filepath.Dir(filepath.Dir(binary)))
	if !releaseVersionShape.MatchString(version) {
		return ""
	}
	return version
}

var doctorToolHints = map[string]string{
	"adb":        "Install Android platform-tools or export ANDROID_HOME pointing at an Android SDK",
	"hdc":        "Install an OpenHarmony SDK and export OHOS_BASE_SDK_HOME; the HMS Core HdcExternal build is rejected",
	"java":       "Install DevEco Studio, whose bundled JBR is used, or put a JDK java on PATH",
	"xcrun":      "Install Xcode and run xcode-select --install for the command line tools",
	"xcodebuild": "Install Xcode and accept its license with sudo xcodebuild -license accept",
}

type doctorFileKind int

const (
	doctorRegularFile doctorFileKind = iota
	doctorExecutable
	doctorDirectory
	doctorOptionalFile
)

type doctorFile struct {
	path string
	kind doctorFileKind
}

// optional returns whether a missing entry is absent by design (a payload
// built --without-ios-physical) instead of an incomplete install.
func (f doctorFile) optional() bool { return f.kind == doctorOptionalFile }

func (f doctorFile) present(root string) bool {
	info, err := os.Stat(filepath.Join(root, f.path))
	if err != nil {
		return false
	}
	switch f.kind {
	case doctorExecutable:
		return info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
	case doctorDirectory:
		return info.Mode().IsDir()
	default:
		return info.Mode().IsRegular()
	}
}

// doctorCheck describes one section's tools, payload files and signing
// selection. run returns the section report, whether it is complete, and
// the flat presence map the legacy report mirrors.
type doctorCheck struct {
	tools           []string
	files           []doctorFile
	signing         func() error
	signingOptional bool
	signingHint     string
}

func (c doctorCheck) run(payload string) (map[string]any, bool, map[string]bool) {
	out := map[string]any{}
	flat := map[string]bool{}
	missing := []string{}
	actions := []string{}

	tools := map[string]bool{}
	for _, name := range c.tools {
		flat[name] = doctorToolPresent(name)
		tools[name] = flat[name]
		if !flat[name] {
			missing = append(missing, name)
			actions = append(actions, doctorToolHints[name])
		}
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}

	files := map[string]bool{}
	missingFiles := []string{}
	optionalMissing := []string{}
	for _, file := range c.files {
		present := file.present(payload)
		files[file.path] = present
		flat[file.path] = present
		if present {
			continue
		}
		if file.optional() {
			optionalMissing = append(optionalMissing, file.path)
			continue
		}
		missingFiles = append(missingFiles, file.path)
		missing = append(missing, file.path)
	}
	out["files"] = files
	if len(missingFiles) > 0 {
		out["missingFiles"] = missingFiles
		actions = append(actions, "Reinstall vilox-device from the signed release archive; the payload is incomplete")
	}
	if len(optionalMissing) > 0 {
		out["optionalMissing"] = optionalMissing
	}

	if c.signing != nil {
		err := c.signing()
		signing := map[string]any{"configured": err == nil}
		if code := errs.CodeOf(err); code != "" {
			signing["error"] = code
		}
		out["signing"] = signing
		if err != nil {
			if c.signingOptional {
				out["signingNote"] = c.signingHint
			} else {
				missing = append(missing, "signing")
				actions = append(actions, c.signingHint)
			}
		}
	}

	out["ready"] = len(missing) == 0
	if len(missing) > 0 {
		out["missing"] = missing
	}
	if len(actions) > 0 {
		out["actions"] = actions
	}
	return out, len(missing) == 0, flat
}

func doctorToolPresent(name string) bool {
	path, err := providers.InstalledToolE(name)
	if err != nil || path == "" || path == name {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}
