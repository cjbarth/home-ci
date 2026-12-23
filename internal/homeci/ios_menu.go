package homeci

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const iosPairGuide = `## Pair a device

1. Connect the unlocked device by USB.
2. Select Trust on the device.
3. In Finder > Locations, select the device.
4. On General, select Show this [device] when on Wi-Fi. Select Apply.
5. Disconnect the cable. Keep both devices on the same network.
6. Make sure the device still shows in Finder > Locations.

## First install

- On the device, enable Settings > Privacy & Security > Developer Mode.
  If the option is not available, try to install the app first.
- If asked, trust the developer in Settings > General > VPN & Device
  Management.
- Unlock the device if the installation waits.

Free development profiles expire after seven days. Run a new build to renew
the app.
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
		fmt.Fprintln(m.out, "\n1. Install xtool and sign in to Apple\n2. Add a deployment\n3. Remove a deployment\n4. Show workflow example\n5. Pair a device\n0. Back (h)")
		if len(rules) == 0 && !exists(iosBinary(root)) {
			fmt.Fprintln(m.out, "Select 1 to install xtool.")
		}
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h", "":
			return nil
		case "1":
			if err := m.setupIOS(rules); err != nil {
				if errors.Is(err, errEndOfInput) {
					return err
				}
				fmt.Fprintln(m.out, "iOS setup: "+err.Error())
			}
			if err := m.pause(); err != nil {
				return err
			}
		case "5":
			fmt.Fprint(m.out, iosPairGuide)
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

func (m *menu) setupIOS(rules []IOSDeployment) error {
	b := hostXToolBuild()
	binary := iosBinary(m.ctl.Root)
	if !b.installed(binary) {
		fmt.Fprintln(m.out, wrap("Home-ci builds xtool "+xtoolVersion+" on this Mac. Allow several minutes."))
		confirm, err := m.yes("Build and install xtool now?")
		if err != nil || !confirm {
			return err
		}
		if err := b.install(m.ctl.Root); err != nil {
			return err
		}
	}
	fmt.Fprintln(m.out, "xtool "+xtoolVersion+" is installed.")
	fmt.Fprintln(m.out, wrap("Use a separate Apple ID. xtool uses an unofficial Apple API and a third-party anisette service."))
	confirm, err := m.yes("Sign in to Apple now?")
	if err != nil || !confirm {
		return err
	}
	fmt.Fprintln(m.out, "\nChecking Apple authentication (up to one minute)...")
	// Provisioning needs no password. Detect a stalled service before
	// asking for credentials, and never print the generated headers.
	if _, err := runTool(time.Minute, nil, nil, binary, "ds", "anisette"); err != nil {
		return fmt.Errorf("Apple authentication setup failed: %w", err)
	}
	if err := run(binary, "auth", "login", "--mode", "password"); err != nil {
		return err
	}
	if len(rules) == 0 {
		fmt.Fprintln(m.out, "\n"+nextText([]string{
			"Pair the device with this Mac (option 5).",
			"Select 2. Add a deployment.",
		}))
	} else {
		fmt.Fprintln(m.out, "\nDeployments resume when the controller is idle.")
	}
	return nil
}

func (m *menu) findIOSDevices(binary string, wait time.Duration) ([]iosDevice, error) {
	for {
		fmt.Fprintln(m.out, "\nSearching for Wi-Fi devices...")
		devices, err := waitIOSDevices(binary, wait)
		if err != nil || len(devices) > 0 {
			return devices, err
		}

		fmt.Fprintln(m.out, "\n"+section("No device on Wi-Fi")+"\n")
		usb, err := listIOSDevices(binary, "--usb")
		switch {
		case err != nil:
			fmt.Fprintln(m.out, "USB check: "+err.Error())
		case len(usb) == 0:
			fmt.Fprintln(m.out, "USB: No device found.")
			fmt.Fprintln(m.out, "Connect the unlocked device. Select Trust if asked.")
		default:
			fmt.Fprintln(m.out, "USB devices:")
			for _, device := range usb {
				fmt.Fprintln(m.out, "- "+device.name)
			}
		}

		fmt.Fprintln(m.out, "\n"+items(true,
			"In Finder > Locations, select the device.",
			"On General, select Show this [device] when on Wi-Fi. Select Apply.",
			"Disconnect USB. Make sure the unlocked device still shows in Finder.",
		))
		fmt.Fprintln(m.out, "\nIf Finder shows the device, but home-ci does not, run:")
		fmt.Fprintf(m.out, "  %q devices --network\n\n", binary)
		retry, err := m.yes("Search again?")
		if err != nil || !retry {
			return nil, err
		}
	}
}

func (m *menu) chooseIOSWorkflow(github *GitHub, repo string) (string, error) {
	workflows, err := github.iosWorkflows(repo)
	if err != nil {
		return "", err
	}
	const manual = "Enter a new workflow filename"
	names := make([]string, 0, len(workflows)+1)
	files := map[string]string{}
	for _, workflow := range workflows {
		label := workflow.Filename
		if workflow.Name != "" {
			label = workflow.Name + " (" + workflow.Filename + ")"
		}
		names = append(names, label)
		files[label] = workflow.Filename
	}
	fmt.Fprintln(m.out, "\nSelect a workflow:")
	chosen, err := m.choose(append(names, manual), false)
	if err != nil || len(chosen) == 0 {
		return "", err
	}
	if chosen[0] == manual {
		return m.input("Workflow filename (Enter to cancel): ")
	}
	return files[chosen[0]], nil
}

func (m *menu) checkIOSArtifact(github *GitHub, rule IOSDeployment, artifact iosArtifact) error {
	if artifact.ID <= 0 || artifact.Size <= 0 || artifact.Size > iosMaxArchive {
		return fmt.Errorf("invalid artifact size or ID")
	}
	dir, err := os.MkdirTemp(m.ctl.Root, "ios-check-")
	if err != nil {
		return err
	}
	defer removeAll(dir)
	data, err := github.DownloadIOSArtifact(rule, artifact)
	if err != nil {
		return err
	}
	_, err = extractIOSIPA(data, artifact, dir)
	return err
}

func (m *menu) compatibleIOSArtifacts(github *GitHub, rule IOSDeployment, run iosRun) (valid, unavailable []string, err error) {
	artifacts, err := github.iosRunArtifacts(rule, run)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int{}
	for _, a := range artifacts {
		counts[a.Name]++
	}
	for _, a := range artifacts {
		if slices.Contains(unavailable, a.Name) {
			continue
		}
		fmt.Fprintf(m.out, "Checking %q... ", a.Name)
		var err error
		if counts[a.Name] != 1 {
			err = fmt.Errorf("more than one artifact has this name")
		} else {
			err = m.checkIOSArtifact(github, rule, a)
		}
		if err != nil {
			unavailable = append(unavailable, a.Name)
			fmt.Fprintln(m.out, "not available: "+err.Error())
		} else {
			valid = append(valid, a.Name)
			fmt.Fprintln(m.out, "IPA found.")
		}
	}
	return valid, unavailable, nil
}

func (m *menu) chooseIOSArtifact(github *GitHub, rule IOSDeployment) (string, error) {
	// A rule can be configured before a first build. Use the default only
	// to query the run; the user still selects or enters the artifact name.
	rule.Artifact = iosArtifactName
	run, err := github.LatestIOSRun(rule)
	var valid, unavailable []string
	if err != nil {
		if e := new(APIError); !errors.As(err, &e) || e.Status != 404 {
			return "", err
		}
		// A new workflow file need not exist on GitHub yet.
		fmt.Fprintln(m.out, "\nNo workflow runs found.")
	} else if run.ID == 0 {
		fmt.Fprintln(m.out, "\nNo successful run on "+rule.Branch+" yet.")
	} else {
		fmt.Fprintln(m.out, "\nChecking artifacts from the latest successful run...")
		valid, unavailable, err = m.compatibleIOSArtifacts(github, rule, run)
		if err != nil {
			return "", err
		}
		if len(valid) > 0 {
			manual := "Enter a future artifact name"
			for slices.Contains(valid, manual) {
				manual += " (not listed)"
			}
			fmt.Fprintln(m.out, "\nSelect an iOS artifact:")
			chosen, err := m.choose(append(valid, manual), false)
			if err != nil || len(chosen) == 0 {
				return "", err
			}
			if chosen[0] != manual {
				return chosen[0], nil
			}
		} else {
			fmt.Fprintln(m.out, "\nNo compatible iOS artifact in the latest successful run.")
		}
	}

	fmt.Fprintln(m.out, "For a future build, upload only app.ipa (see option 4 for an example).")
	for {
		name, err := m.input("Future artifact name [" + iosArtifactName + "] (0 to cancel): ")
		if err != nil || name == "0" {
			return "", err
		}
		if name == "" {
			name = iosArtifactName
		}
		if slices.Contains(unavailable, name) {
			fmt.Fprintln(m.out, "This artifact did not pass the check. Choose a new name or fix the build first.")
			continue
		}
		return name, nil
	}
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
	devices, err := m.findIOSDevices(binary, 15*time.Second)
	if err != nil || len(devices) == 0 {
		return err
	}
	names := make([]string, len(devices))
	for i, device := range devices {
		names[i] = device.name
	}
	fmt.Fprintln(m.out, "Select the device to deploy to:")
	chosen, err := m.choose(names, false)
	if err != nil || len(chosen) == 0 {
		return err
	}
	var rule IOSDeployment
	for _, device := range devices {
		if device.name == chosen[0] {
			rule.UDID = device.udid
			break
		}
	}
	fmt.Fprintln(m.out, "\nSelect a repository:")
	repos := github.Repositories()
	if len(repos) == 0 {
		return fmt.Errorf("no served repositories found. Check Configuration > GitHub connection")
	}
	slices.Sort(repos)
	chosen, err = m.choose(slices.Compact(repos), false)
	if err != nil || len(chosen) == 0 {
		return err
	}
	rule.Repo = chosen[0]
	if rule.Workflow, err = m.chooseIOSWorkflow(github, rule.Repo); err != nil || rule.Workflow == "" {
		return err
	}
	if rule.Branch, err = m.input("Trusted branch [main]: "); err != nil {
		return err
	}
	if rule.Branch == "" {
		rule.Branch = "main"
	}
	if rule.Artifact, err = m.chooseIOSArtifact(github, rule); err != nil || rule.Artifact == "" {
		return err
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
	fmt.Fprintln(m.out, wrap("Select only code you trust. The next idle poll can deploy an earlier successful run."))
	confirm, err := m.yes("Enable automatic deployment?")
	if err != nil || !confirm {
		return err
	}
	if err := saveJSON(filepath.Join(root, iosRulesFile), append(rules, rule)); err != nil {
		return err
	}
	fmt.Fprintln(m.out, "\n"+section("Deployment enabled")+"\n")
	fmt.Fprintln(m.out, items(false,
		"The next idle poll checks the latest successful workflow.",
		"Artifact "+rule.Artifact+": upload only app.ipa. Select 4 for an example.",
		"On first install, enable Developer Mode and trust the developer if asked (option 5).",
	))
	return nil
}

func iosWorkflowExample(artifact string) string {
	return `## Workflow example

Build for iphoneos, not the simulator. The Mac host signs the app.
If the build already makes an IPA, upload it as app.ipa.
Otherwise, set APP_PATH to the device .app and add these steps:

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

Use push or workflow_dispatch on the selected branch.
`
}
