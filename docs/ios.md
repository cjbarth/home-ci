# iOS deployment (experimental)

The Mac host uses the standalone [xtool CLI](https://github.com/xtool-org/xtool)
to sign and install IPA artifacts over Wi-Fi. Keep the Mac awake and the
controller running. You do not need a VPN, another app store or a new VM image.

## Setup

1. Open **Configuration > App deployments** (3, 2).
   Select **1. Install xtool and sign in to Apple**.
   Home-ci builds xtool on the host. It needs Swift 6.2 or later.
   Use a separate Apple ID: xtool uses an unofficial Apple API and an
   external anisette service.
2. Select **5. Pair a device**. Follow the Finder instructions.
   Check that Finder shows the device without the USB cable.
3. Select **2. Add a deployment**. Select the device, repository and workflow.
   Enter the branch. Home-ci downloads and checks the artifacts from the
   latest successful run. Select a compatible IPA artifact or enter a
   new artifact name for a future build. Select only code you trust.
4. Add the IPA artifact to the workflow if necessary. Option 4 shows an
   example. Home-ci can deploy a previous successful run at the next idle poll.

On first install, enable Developer Mode in **Settings > Privacy & Security**.
If the option is not yet available, try the first install.
If asked, trust the developer in **Settings > General > VPN & Device Management**.

Apple's instructions: [Wi-Fi pairing](https://support.apple.com/en-gb/102471)
and [Developer Mode](https://developer.apple.com/documentation/xcode/enabling-developer-mode-on-a-device).

## Build artifact

Build for an iOS device (`iphoneos`), not the simulator.
The host signs the app. Do not put the Apple credentials or signing keys
in the VM or GitHub.

Upload one file named `app.ipa` in the artifact. The IPA must contain
one `Payload/YourApp.app/Info.plist`. The ZIP limit is 512 MiB. The IPA limit is 1 GiB.
Use the artifact name from the deployment rule.

If the build does not make an IPA, set `APP_PATH` to the device app bundle.

```yaml
      - name: Package iOS app
        env:
          APP_PATH: path/to/YourApp.app
        run: |
          staging=$(mktemp -d)
          trap 'rm -rf "$staging"' EXIT
          mkdir -p "$staging/Payload"
          ditto "$APP_PATH" "$staging/Payload/$(basename "$APP_PATH")"
          ditto -c -k --norsrc --keepParent "$staging/Payload" "$GITHUB_WORKSPACE/app.ipa"
      - uses: actions/upload-artifact@v4
        with:
          name: home-ci-ios
          path: app.ipa
          if-no-files-found: error
          compression-level: 0
```

Only successful `push` and `workflow_dispatch` runs on the selected branch
can deploy. Home-ci does not deploy from pull requests or other repositories.
The entire workflow must succeed.

## Deployment

The controller checks for deployments when no job waits. It selects the
latest successful run. It does not install the same run attempt twice.
Failed installs retry after five minutes. They do not change the workflow result.

Check deployment status in the menu. Read `controller.log` for xtool errors.
Remove the rule to stop future installs.

Free development profiles typically expire after seven days.
Run the workflow again to renew the app. Home-ci does not re-sign an unchanged
build. Free accounts also have limits on apps and App IDs.

After the first install, log out of the Mac desktop and test a new build.
Installation from the boot service on a logged-out Mac is not yet verified.

## Troubleshooting

- **No device on Wi-Fi:** Check Finder with the USB cable disconnected.
  Option 2 checks Wi-Fi and USB separately. If Finder shows the device
  but home-ci does not, run the xtool command shown in the menu.
- **xtool setup failed:** Install or update the Apple command-line tools
  if Swift is missing or too old. Select option 1 again.
- **Apple login expired:** Select option 1 and sign in again.
- **Certificate approval required:** The service cannot approve revocation.
  Review `controller.log`. Extract `app.ipa` from the artifact and run
  `~/.home-ci/ios/xtool-1.26.0-homeci.1/xtool install --network --udid DEVICE_UDID app.ipa`
  in your terminal to review the prompt.
- **No artifact:** Check the selected artifact name and expiry.

## Host files

Home-ci checks the pinned xtool source revision and builds
`1.26.0-homeci.1` locally. The build includes a temporary login fix for
[xtool issue 538](https://github.com/xtool-org/xtool/issues/538).
It uses the Mac anisette server at mac-ani.jkcoxson.com. Home-ci reuses the
installed binary. The home-ci release contains no xtool or Apple SDK files.

The standalone CLI uses [file-based storage](https://github.com/xtool-org/xtool/blob/1.26.0/Sources/XKit/Utilities/KeyValueStorage.swift)
in `~/.config/xtool/data`. Do not copy this directory to GitHub or the VM.
The packaged xtool Mac app uses a Keychain that needs a login session.
