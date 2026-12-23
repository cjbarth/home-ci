# iOS app deployment (experimental)

home-ci can install the app from a successful GitHub Actions workflow on an
iPhone or iPad on your local network. The Mac that runs the controller
must be awake. The device can need to be unlocked.

The Mac signs and installs the app with the standalone
[xtool CLI](https://github.com/xtool-org/xtool). The VM has no access to the
Apple credentials or the local network. The GitHub App already has the
Actions read permission for the artifact. You do not need a VPN, another
app store, a paid Apple developer account for a basic app, or a new VM image.

## Set up the Mac and device

1. Set up home-ci on the Mac as usual. Connect it to GitHub and start the
   controller. If this is an existing host, upgrade home-ci first. The
   boot service must run the version that includes iOS deployment. Check
   `status` for the installed version.
2. Press **3** (Configuration), then **2** (App deployments) in the Mac menu,
   or type `configure-ios`. Select **1. Install xtool and sign in to Apple**.
   Home-ci downloads the pinned xtool 1.26.0 source and checks its revision.
   It applies a temporary login fix for [xtool issue 538](https://github.com/xtool-org/xtool/issues/538).
   It builds and installs the standalone CLI with its runtime libraries.
   The build reports version 1.26.0-homeci.1. It uses the Mac anisette
   server at mac-ani.jkcoxson.com. Sign in again after this change.
   These files stay on this Mac. They are not part of the home-ci release.
   Home-ci reuses the installed version on later runs. You do not need to
   build xtool manually.
   If home-ci reports that Swift 6.2 or later is missing, install or update
   Apple's command-line tools or Xcode, then select 1 again.
   Home-ci checks the authentication service before it asks for your password.
   Sign in to Apple when asked. Enter the two-factor authentication code
   and select your development team.
   Pair the unlocked device with Finder over USB. Select **Show this
   [device] when on Wi-Fi** and unplug the cable. Option **5. Show one-time
   setup instructions** has the full pairing and Developer Mode steps.
3. Select **2. Add a deployment**. Select the device. Enter the repository,
   the workflow filename (not the workflow's display name), the branch and
   the Actions artifact name. Confirm the deployment. Select only a
   repository, workflow and branch that you trust.
4. Copy the workflow example from the menu. Make the `APP_PATH` name match
   your build's iOS device `.app` output. If the build already makes an IPA,
   copy it to `app.ipa` instead. Push the workflow to the selected branch.
5. Run the workflow by a push or **Run workflow** on that branch. It must
   succeed. home-ci installs the latest successful build when the Mac is
   idle (this can be a run that succeeded before you added the deployment).
   If the device asks, enable Developer Mode in Settings > Privacy &
   Security and trust the developer in Settings > General > VPN & Device
   Management. Unlock the device if installation waits.

The standalone CLI is important. The packaged xtool Mac app uses the data
protection Keychain, which needs a user login session. The standalone
binary uses [file-based storage](https://github.com/xtool-org/xtool/blob/1.26.0/Sources/XKit/Utilities/KeyValueStorage.swift)
in `~/.config/xtool/data`, with
access limited to your user. Do not copy these files to a VM or GitHub.
xtool uses an unofficial Apple API and an external anisette service for a
free Apple account. Use a separate Apple ID for development.

After the first install, log out of the Mac desktop. Run the workflow
again. Check that the app on the device changes and that the controller
reports installation. The controller runs as your user at boot. The
logged-out installation has not yet been verified on real hardware.

Read Apple's instructions for [Wi-Fi pairing](https://support.apple.com/en-gb/102471)
and [Developer Mode](https://developer.apple.com/documentation/xcode/enabling-developer-mode-on-a-device).

## Workflow

Use `runs-on: home-ci-macos-arm64`. Build for an iOS device (`iphoneos`),
not for the simulator. The guest does not need your Apple signing identity.
An unsigned app with the usual bundle layout is sufficient for basic apps.
For example, for an Xcode project, use `CODE_SIGNING_ALLOWED=NO` in the
`xcodebuild` command. A Flutter project can use `flutter build ios --no-codesign`.
Check that the output is the correct device `.app` for your project.

Add the steps below after the build. Change `APP_PATH` to the actual path
of the app. The artifact name must match the name in the home-ci menu.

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

Only upload one file in the artifact. Name it `app.ipa`. The IPA must hold
`Payload/YourApp.app`. Do not upload an encrypted App Store app. The app
must use capabilities that your development team supports. The artifact ZIP
can be at most 512 MiB. The IPA can be at most 1 GiB.

The workflow must run by `push` or `workflow_dispatch` on the exact branch
that you selected. home-ci does not deploy from pull requests,
`pull_request_target` or `workflow_run` events, from other repositories, or
from failed or cancelled runs. It checks that the repository is one that
home-ci already serves. The job can run on another host: the Mac downloads
the artifact through GitHub. No LAN access is necessary in the guest.

## What happens after a build

The controller checks the deployment rules when no job waits. It selects
the latest successful run, including a new attempt of a run. It downloads
and extracts the IPA to a temporary folder. It calls xtool with the selected
device UDID. It records the last successfully installed run so it does not
install it again after a restart. If a newer run succeeds, home-ci installs
that one instead of an earlier build that did not deploy.

If the device is not available or a deployment fails, home-ci waits five
minutes before it tries again. It does not change the workflow result or
stop the build controller. It removes the temporary files after each attempt.
An install already in progress can take up to five minutes. The download
can also take up to five minutes. The controller starts no other job until
the attempt ends. It checks for jobs again before the next deployment.

The main menu and `status` report each deployment's latest result. Press
**4** (Status and logs), then **2** (View logs). Select `controller.log`
for the xtool output. Press **3**, then **2**, then **3** (Remove a
deployment), to stop future installations to that device from that workflow. An installation in progress can finish.

## If it fails

- **No device on Wi-Fi:** Unlock the device. Make sure both computers are
  on the same local network. Repeat the USB pairing and Wi-Fi option.
- **xtool setup failed:** Read the error. If the Apple tools are missing or
  too old, install or update them, then select option 1 again. Home-ci
  discards an incomplete build and keeps any previous installed binary.
- **Apple login expired:** Press **3**, then **2**, then **1** and sign in again.
- **Certificate approval required:** The service never approves revocation
  of a signing certificate. Review the reason in `controller.log`. Use
  the same Apple ID and xtool CLI in an interactive terminal if you want
  to approve it. Download your workflow's artifact, extract `app.ipa`, then
  run `~/.home-ci/ios/xtool-1.26.0-homeci.1/xtool install --network --udid DEVICE_UDID app.ipa`.
- **No artifact:** Check the upload step and its name. The latest successful
  workflow must contain the named artifact. Run the workflow again if the
  artifact expired.
- **An app expires:** Free development profiles are short-lived (typically
  seven days). The controller installs new builds, not periodic re-signs
  of the same build. Run the workflow again before it expires. Free
  accounts also have restrictions on the number of apps and App IDs.

The feature needs your device and Apple account for a real test. It is
experimental until installation from a logged-out Mac is confirmed.
