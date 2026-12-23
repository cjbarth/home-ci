package homeci

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const iosSetupGuide = `iOS deployment (experimental)

Home-ci installs the latest successful build of a workflow that you choose.
It runs xtool on this Mac, not in a VM. It signs the app and installs it
on a paired device over Wi-Fi. A VPN and an app on the device are not needed.
The Mac must stay awake. The device can need to be unlocked.

1. Select 1, Install xtool and sign in to Apple, in this menu.
   Home-ci downloads, checks, builds and installs the standalone xtool CLI.
   It reuses the installed version on later runs. The first build can take
   several minutes. Do not use sudo or the xtool Mac app.
   Swift 6.2 or later is necessary. If home-ci reports that the command-line
   tools are missing, type xcode-select --install and complete the installer.
   If Swift is too old, update the command-line tools or Xcode first.
   Then select 1 again.

   Use a separate Apple ID for development. A free account is sufficient
   for basic apps; it has app and signing-expiry limits. xtool's password
   authentication uses an unofficial Apple API and a third-party anisette
   service. Do not put your Apple password or signing keys in GitHub.
   Type the Apple ID, password and 2FA code when asked. Select your team.
   Select 1 again to sign in if the Apple authentication session expires.

2. Connect the iPhone or iPad to this Mac with a USB cable. Unlock it.
   Select Trust on the device. In Finder, select the device under Locations.
   On General, select Show this [device] when on Wi-Fi, then Apply.
   Unplug the cable. Put the device and the Mac on the same local network.
   On the device, turn on Settings > Privacy & Security > Developer Mode
   if available. Restart the device and confirm. If the option is absent,
   try the first development app install, then follow the on-device prompts.

3. Select 2, Add a deployment. Home-ci checks for devices on Wi-Fi.
   Select your device and the workflow that builds your app.

4. In the workflow that builds the iOS app, upload an IPA with the artifact
   name that you select here. The ZIP created by upload-artifact must have
   exactly one file named app.ipa at its top level. The IPA itself must have
   the usual Payload/app-name.app layout. It can be unsigned. Use your own
   app, not an encrypted App Store download. The menu prints an example.

5. Push to the branch, or use Run workflow in GitHub Actions on that branch.
   When the entire workflow succeeds and the host is idle, home-ci deploys
   it. If necessary, unlock the device. On first install, trust the developer
   in Settings > General > VPN & Device Management and enable Developer Mode.
   Check deployment status in this menu and the controller.log file.
   After the first install, log out of the Mac desktop and run another build
   to verify deployment from the boot service. This has not yet been tested
   on a logged-out Mac. Do not turn off the Mac or its network.

   Free development profiles expire (typically after seven days). This
   feature installs new successful builds; it does not renew an unchanged
   build. Run the workflow again to renew the app. Apple can ask for a new
   login or certificate approval. The service never answers those prompts.
`

func (m *menu) configureIOS(github *GitHub) error {
	root := m.ctl.Root
	for {
		rules, err := readIOSRules(root)
		if err != nil {
			return err
		}
		fmt.Fprintln(m.out, "\n"+section("iOS deployment")+"\n")
		for _, line := range iosStatusLines(root) {
			fmt.Fprintln(m.out, line)
		}
		fmt.Fprintln(m.out, "\n1. Install xtool and sign in to Apple\n2. Add a deployment\n3. Remove a deployment\n4. Show workflow example\n5. Show one-time setup instructions\n0. Back (h)")
		if len(rules) == 0 && !exists(iosBinary(root)) {
			fmt.Fprintln(m.out, "Start with 1. The standalone xtool CLI is not installed.")
		}
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h", "":
			return nil
		case "1":
			if err := m.setupIOS(); err != nil {
				if errors.Is(err, errEndOfInput) {
					return err
				}
				fmt.Fprintln(m.out, "iOS setup: "+err.Error())
			}
			if err := m.pause(); err != nil {
				return err
			}
		case "5":
			fmt.Fprint(m.out, iosSetupGuide)
			if err := m.pause(); err != nil {
				return err
			}
		case "2":
			if err := m.addIOSDeployment(github, rules); err != nil {
				if errors.Is(err, errEndOfInput) {
					return err
				}
				fmt.Fprintln(m.out, "iOS deployment: "+err.Error())
			}
			if err := m.pause(); err != nil {
				return err
			}
		case "3":
			if len(rules) == 0 {
				fmt.Fprintln(m.out, "No deployments to remove.")
				continue
			}
			names := make([]string, len(rules))
			for i, rule := range rules {
				names[i] = rule.description()
			}
			chosen, err := m.choose(names, false)
			if err != nil {
				return err
			}
			if len(chosen) == 0 {
				continue
			}
			confirm, err := m.yes("Remove this deployment? An install already in progress can finish.")
			if err != nil {
				return err
			}
			if !confirm {
				continue
			}
			for i, name := range names {
				if name == chosen[0] {
					rules = append(rules[:i], rules[i+1:]...)
					break
				}
			}
			if err := saveJSON(filepath.Join(root, iosRulesFile), rules); err != nil {
				return err
			}
		case "4":
			artifact := iosArtifactName
			if len(rules) > 0 {
				names := make([]string, len(rules))
				for i, rule := range rules {
					names[i] = rule.description()
				}
				chosen, err := m.choose(names, false)
				if err != nil {
					return err
				}
				if len(chosen) == 0 {
					continue
				}
				for i, name := range names {
					if name == chosen[0] {
						artifact = rules[i].Artifact
						break
					}
				}
			}
			fmt.Fprintln(m.out, iosWorkflowExample(artifact))
			if err := m.pause(); err != nil {
				return err
			}
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
		}
	}
}

func (m *menu) setupIOS() error {
	b := hostXToolBuild()
	binary := iosBinary(m.ctl.Root)
	if !b.installed(binary) {
		fmt.Fprintln(m.out, wrap("Home-ci will download and build the standalone xtool "+xtoolVersion+" CLI on this Mac. The build can take several minutes. It does not install the xtool Mac app or change your VM images."))
		confirm, err := m.yes("Build and install xtool now?")
		if err != nil || !confirm {
			return err
		}
		if err := b.install(m.ctl.Root); err != nil {
			return err
		}
	}
	fmt.Fprintln(m.out, "xtool "+xtoolVersion+" is installed.")
	fmt.Fprintln(m.out, wrap("Use a separate Apple ID for development. xtool uses an unofficial Apple API and a third-party anisette service. Enter your credentials and two-factor code when xtool asks. Select your development team. If you are already signed in, you can skip this step."))
	confirm, err := m.yes("Sign in to Apple now?")
	if err != nil {
		return err
	}
	if confirm {
		fmt.Fprintln(m.out, "Checking Apple authentication (up to one minute)...")
		// Provisioning needs no password. Detect a stalled service before
		// asking for credentials, and never print the generated headers.
		if _, err := runTool(time.Minute, nil, nil, binary, "ds", "anisette"); err != nil {
			return fmt.Errorf("Apple authentication setup failed: %w", err)
		}
		if err := run(binary, "auth", "login", "--mode", "password"); err != nil {
			return err
		}
	}
	fmt.Fprint(m.out, iosSetupGuide)
	return nil
}

func (m *menu) addIOSDeployment(github *GitHub, rules []IOSDeployment) error {
	root := m.ctl.Root
	if github == nil {
		return fmt.Errorf("connect this Mac to GitHub first (Configuration > GitHub connection)")
	}
	binary := iosBinary(root)
	if !hostXToolBuild().installed(binary) {
		return fmt.Errorf("select 1 to install the standalone xtool CLI first")
	}
	out, err := runTool(15*time.Second, nil, nil, binary, "auth", "status")
	if err != nil || !strings.Contains(out, "Logged in.") {
		return fmt.Errorf("select 1 to sign in to Apple")
	}
	out, err = runTool(30*time.Second, nil, nil, binary, "devices", "--network", "--no-wait")
	if err != nil {
		return err
	}
	devices := map[string]string{}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		_, id, ok := strings.Cut(line, "]: ")
		id = strings.TrimSpace(id)
		if ok && iosUDIDPattern.MatchString(id) {
			name := strings.TrimSpace(line)
			if _, duplicate := devices[name]; !duplicate {
				names = append(names, name)
				devices[name] = id
			}
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("no devices on Wi-Fi; unlock the device and follow step 2 in the instructions (option 5)")
	}
	fmt.Fprintln(m.out, "Select the device to deploy to:")
	chosen, err := m.choose(names, false)
	if err != nil || len(chosen) == 0 {
		return err
	}
	rule := IOSDeployment{UDID: devices[chosen[0]]}
	if rule.Repo, err = m.input("Repository (OWNER/NAME; Enter to cancel): "); err != nil || rule.Repo == "" {
		return err
	}
	if rule.Workflow, err = m.input("Workflow filename, for example ios.yml (Enter to cancel): "); err != nil || rule.Workflow == "" {
		return err
	}
	if rule.Branch, err = m.input("Trusted branch [main]: "); err != nil {
		return err
	}
	if rule.Branch == "" {
		rule.Branch = "main"
	}
	if rule.Artifact, err = m.input("Actions artifact name [" + iosArtifactName + "]: "); err != nil {
		return err
	}
	if rule.Artifact == "" {
		rule.Artifact = iosArtifactName
	}
	if err := github.iosRepository(rule); err != nil {
		return err
	}
	for _, old := range rules {
		if old.key() == rule.key() {
			return fmt.Errorf("this deployment already exists")
		}
	}
	fmt.Fprintln(m.out, "\n"+rule.description())
	fmt.Fprintln(m.out, wrap("Only select a workflow and branch whose code you trust. The latest successful push or manually run workflow, including a previous run, will install an app on your device. The VM has no access to your Apple credentials."))
	confirm, err := m.yes("Enable automatic deployment?")
	if err != nil || !confirm {
		return err
	}
	if err := saveJSON(filepath.Join(root, iosRulesFile), append(rules, rule)); err != nil {
		return err
	}
	fmt.Fprintln(m.out, "\nDeployment enabled. The controller reads it on its next idle poll. Make sure it is running.")
	fmt.Fprintln(m.out, iosWorkflowExample(rule.Artifact))
	fmt.Fprintln(m.out, wrap("Push to the chosen branch or run the workflow there. Read deployment status under Status and logs. If installation fails, follow the message and read controller.log. No image rebuild is necessary."))
	return nil
}

func iosWorkflowExample(artifact string) string {
	return `In the workflow, add these steps after the iOS build. Replace APP_PATH with
the actual path of the device .app produced by your build. Build for
iphoneos (not iphonesimulator). Do not sign in to Apple inside the VM.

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
          name: ` + fmt.Sprintf("%q", artifact) + `
          path: app.ipa
          if-no-files-found: error
          compression-level: 0

Use the home-ci-macos-arm64 runner. The workflow must trigger on push or
workflow_dispatch for the branch you selected. If your build already makes
an IPA, copy it to app.ipa instead of running the Package step.
`
}
