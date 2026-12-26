# Vilox Device

Single-host Android, iOS and HarmonyOS automation for Go programs and local stdio MCP clients. A client owns the native launcher, execution session and device lock until release. Independent hosts use the same per-user device lock as Vilox Engine.

Use this module when a program only needs to list, prepare, observe and act on devices. For the full product with workspaces, TypeScript cases, runs, capture and the Studio UI, install [Vilox](https://github.com/vilox-io/vilox) instead; its Engine embeds the signed Device Runtime published from this repository.

## Install a published build

The distribution targets Apple silicon macOS. Installation requires Python 3, OpenSSL 3, curl, tar and shasum. The installer verifies the signed release and selects its immutable directory.

```sh
curl -fsSL https://raw.githubusercontent.com/vilox-io/vilox-device/main/cmd/vilox-device/install.sh | sh
~/.vilox-device/bin/vilox-device version
~/.vilox-device/bin/vilox-device doctor
~/.vilox-device/bin/vilox-device update
```

Configure the MCP client to launch the absolute path to that binary with argument `mcp`. Restart that client after updating. A local development archive can instead be extracted to its own directory and launched from `vilox-device/bin/vilox-device` inside it.

## MCP

Use tool `vilox_device` with the following arguments in the same stdio session. Select a real ID from the first response.

```json
{"action":"list"}
{"action":"prepare","deviceId":"DEVICE_ID"}
{"action":"observe","deviceId":"DEVICE_ID","projection":"combined"}
{"action":"act","deviceId":"DEVICE_ID","input":{"action":"tap","selector":{"text":"Continue"}}}
{"action":"release","deviceId":"DEVICE_ID"}
```

Tool `vilox_app` supports list, install (absolute path), launch, stop and uninstall (appId) on a prepared device. Launch accepts optional `arguments` (a string map) and `abilityName`. The native iOS executor supports Enter and Backspace for key actions. Home and Back depend on the platform. For a directed swipe supply `input.x`, `input.y` and `input.to` as an object with numeric x and y. If a runner exits, release its session and prepare again before observing the device. Releasing a session or ending the client closes its resources. Input failures may carry an unknown effect. Inspect the current screen before deciding how to proceed.

## Go

Add the module at the published release tag:

```sh
go get github.com/vilox-io/vilox-device@v0.1.2
```

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    device "github.com/vilox-io/vilox-device"
    "github.com/vilox-io/vilox-device/contracts"
)

func main() {
    if err := inspect(); err != nil { log.Fatal(err) }
}

func inspect() error {
    ctx := context.Background()
    client := device.Client{Payload: os.Getenv("VILOX_DEVICE_RUNTIME")}
    session, err := client.Open(ctx, os.Getenv("DEVICE_ID"))
    if err != nil { return err }
    defer session.Close()
    frame, err := session.Observe(ctx, contracts.ObserveTree)
    if err != nil { return err }
    fmt.Println(frame.AppContext, len(frame.Tree))
    return nil
}
```

Set `VILOX_DEVICE_RUNTIME` to the extracted Runtime directory containing `native/`, `templates/` and `device-runtime.json`. After a managed install, that is `~/.vilox-device/versions/VERSION`; keep the module version and the Runtime version identical. Use `client.List(ctx)` to obtain device IDs. Pass explicit context deadlines for bounded work.

## Signing and building

Android uses the local JDK, Android SDK and the signing identity in `~/.vilox/android/identity`. iOS requires Xcode. Physical iOS and HarmonyOS preparation read the existing local signing profiles. See [signing configuration](SIGNING.md). Preserve the original signing identity for in-place upgrades.

```sh
python3 contracts/generate.py --check
go build ./...
go vet ./...
go test ./...
npm ci --ignore-scripts
node --test device/harmony/tests/*.test.mjs
python3 third_party/scrcpy/build.py --gradle /path/to/gradle --android-sdk "$ANDROID_HOME"
python3 packaging/runtime.py --gradle /path/to/gradle --output dist/runtime
python3 packaging/release.py build --runtime dist/runtime --output dist/assets
python3 packaging/release.py verify --assets dist/assets
```

The build uses Gradle 8.13, JDK 17, Android SDK 36, Xcode, DevEco Studio and OpenHarmony SDK. Build both HAP modules in one runtime build. Run `python3 contracts/generate.py` after changing executor inputs. For UiTest bridge changes run `python3 scripts/build-harmony.py --bridge-only` and include both bridge binaries.

Set VERSION before building. Build each release once and reuse its Runtime archive for the matching Vilox module pin. For public distribution pass `--signing-key` to the release build with the matching external Ed25519 PKCS8 PEM and publish both archives, SHA256SUMS and SHA256SUMS.sig under the matching v-prefixed tag. Unsigned builds are local candidates.

## License

Vilox Device is licensed under the [MIT Non-Commercial License](LICENSE): free for personal, academic, educational and community use; commercial use of any kind requires a separate written license from the copyright holder. See [NOTICE](NOTICE) for third-party components and their own license information.
