package homeci

// The terminal menu. Every change runs the host command that makes it.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// interactive reports whether stdin is a terminal.
func interactive() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

type menu struct {
	ctl *Controller
	in  *bufio.Reader
	out io.Writer
	key func() (string, error)
}

var errEndOfInput = errors.New("end of input")
var errMenuUpdated = errors.New("menu program was updated")

func (m *menu) input(prompt string) (string, error) {
	fmt.Fprint(m.out, prompt)
	line, err := m.in.ReadString('\n')
	if err != nil && line == "" {
		return "", errEndOfInput
	}
	return strings.TrimSpace(line), nil
}

// newestKey is the newest GitHub App key in Downloads, where a browser saves
// it, or "".
func newestKey() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	keys, _ := filepath.Glob(filepath.Join(home, "Downloads", "*.private-key.pem"))
	newest, at := "", time.Time{}
	for _, key := range keys {
		if info, err := os.Stat(key); err == nil && info.ModTime().After(at) {
			newest, at = key, info.ModTime()
		}
	}
	return newest
}

func (m *menu) yes(prompt string) (bool, error) {
	answer, err := m.keyChoice(prompt + " [y/N] ")
	if strings.EqualFold(answer, "q") {
		return false, errEndOfInput
	}
	return strings.EqualFold(answer, "y"), err
}

func (m *menu) confirmBuild(action string, bases []string) error {
	if len(bases) == 0 {
		fmt.Fprintln(m.out, "No images to build.")
		return nil
	}
	fmt.Fprintln(m.out, "Images: "+strings.Join(bases, ", "))
	build, err := m.yes("Build these images?")
	if build {
		launch(append([]string{action}, bases...)...)
	}
	return err
}

// chooseOne pages through longer lists so each choice takes one key.
func (m *menu) chooseOne(items []string) ([]string, error) {
	const pageSize = 9
	for start := 0; ; {
		end := min(start+pageSize, len(items))
		if len(items) > pageSize {
			fmt.Fprintf(m.out, "\nPage %d of %d\n\n", start/pageSize+1, (len(items)+pageSize-1)/pageSize)
		}
		for i, item := range items[start:end] {
			fmt.Fprintf(m.out, "%d. %s\n", i+1, item)
		}
		if end < len(items) {
			fmt.Fprintln(m.out, "j / + / =  Next page")
		}
		if start > 0 {
			fmt.Fprintln(m.out, "k / -      Previous page")
		}
		fmt.Fprintln(m.out, "0. Back (h)")
		choice, err := m.selectKey()
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(choice) {
		case "0", "h":
			return nil, nil
		case "j", "+", "=":
			if end < len(items) {
				start = end
				continue
			}
		case "k", "-":
			if start > 0 {
				start -= pageSize
				continue
			}
		default:
			if n, err := strconv.Atoi(choice); err == nil && n >= 1 && n <= end-start {
				return []string{items[start+n-1]}, nil
			}
		}
		fmt.Fprintln(m.out, "Invalid selection.")
	}
}

// choose lists items by number and returns the chosen ones.
func (m *menu) choose(items []string, multiple bool) ([]string, error) {
	if !multiple {
		return m.chooseOne(items)
	}
	for i, item := range items {
		fmt.Fprintf(m.out, "%d. %s\n", i+1, item)
	}
	choice, err := m.input("Numbers (space separated), all, or 0/h/Enter to cancel: ")
	choice = strings.ToLower(choice)
	if err != nil || choice == "" {
		return nil, err
	}
	if choice == "q" {
		return nil, errEndOfInput
	}
	if choice == "h" || choice == "0" {
		return nil, nil
	}
	if choice == "all" {
		return items, nil
	}
	var chosen []string
	seen := map[string]bool{}
	for _, field := range strings.Fields(choice) {
		n, err := strconv.Atoi(field)
		if err != nil || n < 1 || n > len(items) {
			fmt.Fprintln(m.out, "Invalid selection.")
			return nil, nil
		}
		if !seen[items[n-1]] {
			seen[items[n-1]] = true
			chosen = append(chosen, items[n-1])
		}
	}
	return chosen, nil
}

func (m *menu) logs() error {
	folder := filepath.Join(m.ctl.Root, "logs")
	paths, _ := filepath.Glob(filepath.Join(folder, "*.log"))
	if len(paths) == 0 {
		fmt.Fprintln(m.out, "No logs.")
		return m.pause()
	}
	modified := map[string]int64{}
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil {
			modified[path] = info.ModTime().UnixNano()
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return modified[paths[i]] > modified[paths[j]] })
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = filepath.Base(path)
	}
	selected, err := m.choose(names, false)
	if len(selected) == 0 {
		return err
	}
	path := filepath.Join(folder, selected[0])
	data, _ := os.ReadFile(path)
	if len(data) > 65536 {
		data = data[len(data)-65536:]
	}
	lines := splitLines(strings.ToValidUTF8(string(data), "\uFFFD"))
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	fmt.Fprintln(m.out, strings.Join(lines, "\n"))
	fmt.Fprintln(m.out, "Full log: "+path)
	return m.pause()
}

const menuOptions = `
1. Manage images
2. Manage controller
3. Configuration
4. Status and logs
5. Update home-ci
0. Exit (q)`

func runMenu(ctl *Controller) int {
	if !interactive() {
		fmt.Fprintln(os.Stderr, wrap(fmt.Sprintf("The menu needs an interactive terminal. Use %s for the commands.", command("--help"))))
		return 2
	}
	m := newMenu(ctl)
	err := m.loop()
	if errors.Is(err, errMenuUpdated) {
		// The previous menu runs the old code until its process exits.
		return launch("menu")
	}
	if errors.Is(err, errEndOfInput) {
		fmt.Fprintln(m.out)
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, wrap("home-ci: "+err.Error()))
		return 1
	}
	return 0
}

func (m *menu) loop() error {
	for {
		ctl := m.ctl
		settings, err := loadRecord(filepath.Join(ctl.Root, "config.json"))
		if err != nil {
			return err
		}
		if err := ctl.reloadSchedule(); err != nil {
			return err
		}
		state := serviceState()
		free, err := freeGiB(ctl.Root)
		if err != nil {
			return err
		}
		fmt.Fprintln(m.out, "\n"+strings.Join(hostOverview(ctl, settings, state, version(), installedVersion(ctl.Root), free), "\n"))
		fmt.Fprintln(m.out, "\n"+nextText(nextSteps(ctl, settings, state)))
		fmt.Fprintln(m.out, menuOptions)
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0":
			return nil
		case "h":
			continue
		case "1":
			err = m.images()
		case "2":
			err = m.controllerMenu()
		case "3":
			err = m.configuration()
		case "4":
			err = m.diagnostics()
		case "5":
			err = m.updates()
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
		}
		if err != nil {
			return err
		}
	}
}

func (m *menu) updates() error {
	for {
		current := version()
		channel := updateChannel(current)
		other := edgeTag
		if channel == edgeTag {
			other = stableChannel
		}
		fmt.Fprintln(m.out, "\n"+section("Update home-ci")+"\n")
		fmt.Fprintln(m.out, "Update channel: "+channel)
		fmt.Fprintf(m.out, "\n1. Update in current channel (%s)\n2. Switch to %s channel\n0. Back (h)\n", channel, other)
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		to := channel
		switch choice {
		case "0", "h":
			return nil
		case "1":
		case "2":
			to = other
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
			continue
		}
		_, target, err := releaseForUpgrade(to, current)
		if err != nil {
			fmt.Fprintln(m.out, "home-ci: "+err.Error())
		} else {
			fmt.Fprintln(m.out, "This program: "+current+"; selected release: "+target)
			if target == current && installedVersion(m.ctl.Root) == target {
				fmt.Fprintln(m.out, "home-ci is up to date.")
			} else {
				yes, err := m.yes("Install this version?")
				if err != nil {
					return err
				}
				if !yes {
					continue
				}
				if launch("upgrade", "--to", to) == 0 {
					return errMenuUpdated
				}
			}
		}
		if err := m.pause(); err != nil {
			return err
		}
	}
}

func (m *menu) images() error {
	for {
		if err := m.ctl.reloadSchedule(); err != nil {
			return err
		}
		rows, err := inspect(m.ctl, false)
		if err != nil {
			return err
		}
		fmt.Fprintln(m.out, "\n"+section("Manage images")+"\n")
		showImages(m.out, rows)
		fmt.Fprintf(m.out, "\nAutomatic rebuilds: %s, 01:00 local time. Due rebuilds go before new jobs.\n", weekdays[m.ctl.Schedule.Night])
		fmt.Fprintln(m.out, "\n1. Build missing images\n2. Check for updates\n3. Build or rebuild selected images\n4. Rebuild schedule\n0. Back (h)")
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h":
			return nil
		case "1":
			var missing []string
			for _, row := range rows {
				if row.Missing {
					missing = append(missing, row.BaseID)
				}
			}
			err = m.confirmBuild("install", missing)
		case "2":
			fmt.Fprintln(m.out, "Checking source metadata. No images are downloaded.")
			checked, e := inspect(m.ctl, true)
			if e != nil {
				return e
			}
			showImages(m.out, checked)
			var due []string
			failed := false
			for _, row := range checked {
				failed = failed || row.CheckFailed
				if row.Due {
					due = append(due, row.BaseID)
				}
			}
			if failed {
				fmt.Fprintln(m.out, "Some images could not be checked. See the status table.")
			}
			if len(due) > 0 {
				err = m.confirmBuild("refresh", due)
			} else if !failed {
				fmt.Fprintln(m.out, "No images to refresh.")
			}
		case "3":
			var chosen []string
			if chosen, err = m.choose(hostBases(), true); err == nil {
				if len(chosen) == 0 {
					continue
				}
				err = m.confirmBuild("refresh", chosen)
			}
		case "4":
			if err := m.rebuildSchedule(); err != nil {
				return err
			}
			continue
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
			continue
		}
		if err != nil {
			return err
		}
		if err := m.pause(); err != nil {
			return err
		}
	}
}

func (m *menu) rebuildSchedule() error {
	for {
		if err := m.ctl.reloadSchedule(); err != nil {
			return err
		}
		bases, err := m.ctl.BaseRecords()
		if err != nil {
			return err
		}
		current := m.ctl.Schedule
		now := m.ctl.Clock()
		fmt.Fprintln(m.out, rebuildScheduleText("Rebuild schedule", current, bases, now))
		fmt.Fprintln(m.out, "\n1. Change rebuild day\n2. Change weekly rotation\n0. Back (h)")
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		proposed := current
		switch choice {
		case "0", "h":
			return nil
		case "1":
			fmt.Fprintln(m.out, section("Rebuild day")+"\n")
			chosen, err := m.choose(weekdays, false)
			if err != nil {
				return err
			}
			if len(chosen) == 0 {
				continue
			}
			proposed.Night = slices.Index(weekdays, chosen[0])
		case "2":
			fmt.Fprintln(m.out, section("Weekly rotation")+"\n")
			fmt.Fprintln(m.out, wrap("Each rotation shifts all images to different weeks. Choose a rotation to preview its dates."))
			choices := make([]string, RefreshSlots)
			for i := range choices {
				option := current
				option.Week = i
				choices[i] = fmt.Sprintf("Rotation %d", i+1)
				if ids := hostBases(); len(ids) > 0 {
					choices[i] += fmt.Sprintf(" (next %s slot: %s)", ids[0], option.next(ids[0], now).Format("Mon 2006-01-02"))
				}
				if i == current.Week {
					choices[i] += " [current]"
				}
			}
			chosen, err := m.choose(choices, false)
			if err != nil {
				return err
			}
			if len(chosen) == 0 {
				continue
			}
			proposed.Week = slices.Index(choices, chosen[0])
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
			continue
		}
		if proposed == current {
			fmt.Fprintln(m.out, "The schedule is unchanged.")
			fmt.Fprintln(m.out)
			continue
		}
		fmt.Fprintln(m.out, "\n"+rebuildScheduleText("Proposed rebuild schedule", proposed, bases, now)+"\n")
		yes, err := m.yes("Save this schedule?")
		if err != nil {
			return err
		}
		if yes {
			if err := m.ctl.saveSchedule(proposed); err != nil {
				return err
			}
			fmt.Fprintln(m.out, "Schedule saved. The controller uses it before its next job or rebuild.")
			if err := m.pause(); err != nil {
				return err
			}
		}
		fmt.Fprintln(m.out)
	}
}

func (m *menu) controllerMenu() error {
	for {
		state := serviceState()
		running := serviceRunning(state) && !exists(m.ctl.DrainFile)
		action := "Start controller"
		if running {
			action = "Stop controller after current job"
		}
		if strings.EqualFold(state, "Not installed") {
			action = "Install and start controller"
		}
		displayState := state
		if exists(m.ctl.DrainFile) {
			displayState += "; stops after its current job"
		}
		fmt.Fprintf(m.out, "\n%s\n\nController: %s\n1. %s\n0. Back (h)\n", section("Manage controller"), displayState, action)
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h":
			return nil
		case "1":
			ok, err := m.yes(action + "?")
			if err != nil {
				return err
			}
			if ok {
				if running {
					launch("stop")
				} else {
					launch("start")
				}
				if err := m.pause(); err != nil {
					return err
				}
				return nil
			}
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
		}
	}
}

func (m *menu) configuration() error {
	for {
		fmt.Fprintln(m.out, "\n"+section("Configuration")+"\n\n1. GitHub connection\n2. App deployments\n0. Back (h)")
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h":
			return nil
		case "1":
			if err := m.configureGitHub(); err != nil {
				return err
			}
			if err := m.pause(); err != nil {
				return err
			}
		case "2":
			if err := m.appDeployments(); err != nil {
				return err
			}
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
		}
	}
}

func (m *menu) appDeployments() error {
	// The category and key are the same on both hosts. Only the Mac offers
	// the iOS setup actions; this is the place for other device types later.
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(m.out, "\n"+section("App deployments")+"\n")
		fmt.Fprintln(m.out, wrap("iOS deployment is configured on the Mac host. Select Configuration, then App deployments there. Windows has no local deployment configuration."))
		return m.pause()
	}
	// Reload GitHub settings changed earlier in this menu.
	settings, err := loadRecord(filepath.Join(m.ctl.Root, "config.json"))
	if err != nil {
		return err
	}
	if err := secureRoot(m.ctl.Root); err != nil {
		return err
	}
	return m.configureIOS(githubFor(settings))
}

func (m *menu) imageTools() error {
	for {
		all, err := m.ctl.Tools()
		if err != nil {
			return err
		}
		var choices []string
		ids := map[string]string{}
		for _, id := range hostBases() {
			choice := fmt.Sprintf("%s (%s)", id, count(len(all[id]), "recorded item", ""))
			choices = append(choices, choice)
			ids[choice] = id
		}
		fmt.Fprintln(m.out, "\n"+section("Image tools and packages")+"\n")
		fmt.Fprintln(m.out, "Select an image to see what its next rebuild installs.")
		fmt.Fprintln(m.out)
		chosen, err := m.choose(choices, false)
		if err != nil || len(chosen) == 0 {
			return err
		}
		id := ids[chosen[0]]
		var tools, packages []string
		for _, key := range sortedKeys(all[id]) {
			install := all[id][key].Install
			if pkg, ok := strings.CutPrefix(install, "package "); ok {
				packages = append(packages, pkg)
			} else {
				tools = append(tools, install)
			}
		}
		fmt.Fprintln(m.out, section(id+" — next rebuild"))
		for _, group := range []struct {
			title  string
			values []string
		}{{"Tools", tools}, {"System packages", packages}} {
			fmt.Fprintf(m.out, "\n### %s (%d)\n\n", group.title, len(group.values))
			if len(group.values) == 0 {
				fmt.Fprintln(m.out, "None recorded.")
			} else {
				fmt.Fprintln(m.out, items(false, group.values...))
			}
		}
		fmt.Fprintln(m.out, "\n"+wrap("This list comes from job logs. It does not include the operating system, standard image tools, or custom setup scripts."))
		if err := m.pause(); err != nil {
			return err
		}
	}
}

func (m *menu) diagnostics() error {
	for {
		fmt.Fprintln(m.out, "\n"+section("Status and logs")+"\n\n1. Detailed host status\n2. View logs\n3. Image tools and packages\n0. Back (h)")
		choice, err := m.selectKey()
		if err != nil {
			return err
		}
		switch choice {
		case "0", "h":
			return nil
		case "1":
			settings, err := loadRecord(filepath.Join(m.ctl.Root, "config.json"))
			if err != nil {
				return err
			}
			free, err := freeGiB(m.ctl.Root)
			if err != nil {
				return err
			}
			if err := m.ctl.reloadSchedule(); err != nil {
				return err
			}
			fmt.Fprintln(m.out, statusText(m.ctl, settings, serviceState(), version(), installedVersion(m.ctl.Root), free))
		case "2":
			if err := m.logs(); err != nil {
				return err
			}
			continue
		case "3":
			if err := m.imageTools(); err != nil {
				return err
			}
			continue
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
			continue
		}
		if err := m.pause(); err != nil {
			return err
		}
	}
}

func (m *menu) configureGitHub() error {
	fmt.Fprintln(m.out, "\n"+section("Connect to GitHub")+"\n")
	fmt.Fprintln(m.out, items(false,
		"home-ci reaches GitHub through a GitHub App of your own.",
		"You make the App once, on your GitHub account. Each of your computers that runs home-ci uses it.",
		"The App lets your computers see the jobs that wait in your repositories, and start a runner for each."))
	fmt.Fprintln(m.out)
	made, err := m.yes("Did you already make the App on another computer?")
	if err != nil {
		return err
	}
	if !made {
		args := []string{"create-app"}
		fmt.Fprintln(m.out, "\n"+wrap("The App is made on the GitHub account that your browser is signed in to, "+
			"and home-ci runs the jobs of that account's repositories.")+"\n")
		more, err := m.yes("Will home-ci also run the jobs of other accounts or organizations?")
		if err != nil {
			return err
		}
		if more {
			others, err := m.input("Type their names, separated by spaces: ")
			if err != nil {
				return err
			}
			if names := strings.Fields(others); len(names) > 0 {
				args = append(args, "--public")
				for _, name := range names {
					args = append(args, "--owner", name)
				}
				fmt.Fprintln(m.out, "\n"+wrap("The App is then public, so that their owners can install it. "+
					"home-ci runs the jobs of your account and of these accounts, and of no others."))
			}
		}
		fmt.Fprintln(m.out, "\n"+section("Make the App")+"\n")
		fmt.Fprintln(m.out, "Your browser opens GitHub:")
		fmt.Fprintln(m.out, items(true,
			"Sign in if it asks, with the account to make the App on.",
			"Give the App a name that you recognize, for example home-ci and your account's name.",
			"Select Create GitHub App."))
		fmt.Fprintln(m.out)
		launch(args...)
		return nil
	}
	fmt.Fprintln(m.out, "\n"+section("Use the App that you made on another computer")+"\n")
	fmt.Fprintln(m.out, "This computer gets a key of its own for the App:")
	fmt.Fprintln(m.out, items(true,
		"Open https://github.com/settings/apps and select Edit next to your App.",
		"Select Credentials, then the Key pairs tab, and make a new key. Your browser downloads the key file."))
	fmt.Fprintln(m.out)
	appID, err := m.input(wrap("The App ID: the number at the top of the App's General page (Enter to "+
		"cancel):") + " ")
	if err != nil || appID == "" {
		return err
	}
	path := ""
	if found := newestKey(); found != "" {
		use, err := m.input(wrap("Use the key file "+found+"?") + " [Y/n] ")
		if err != nil {
			return err
		}
		if use == "" || strings.EqualFold(use, "y") {
			path = found
		}
	}
	if path == "" {
		// An administrator's terminal takes no file dragged from File
		// Explorer, which runs with fewer rights.
		hint := "drag it into this window, or type its path"
		if runtime.GOOS == "windows" {
			hint = "in File Explorer, right-click it, select Copy as path, and paste it here with Ctrl+V"
		}
		path, err = m.input(wrap("The downloaded key file: "+hint+" (Enter to cancel):") + " ")
		path = strings.Trim(path, `"' `)
		if err != nil || path == "" {
			return err
		}
	}
	owners, err := m.input(wrap("The accounts and organizations whose jobs to run, yours too, separated by "+
		"spaces (Enter to cancel):") + " ")
	if err != nil || strings.TrimSpace(owners) == "" {
		return err
	}
	args := []string{"configure-github", "--app-id", appID, "--private-key", path}
	for _, owner := range strings.Fields(owners) {
		args = append(args, "--owner", owner)
	}
	if launch(args...) != 0 || !exists(path) || sameFile(path, filepath.Join(stateRoot(), "github-app.pem")) {
		return nil
	}
	// home-ci stored its own copy, where only administrators read it.
	remove, err := m.yes("home-ci keeps its own copy of the key. Delete the downloaded file?")
	if err != nil || !remove {
		return err
	}
	return os.Remove(path)
}
