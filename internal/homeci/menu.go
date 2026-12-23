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
}

var errEndOfInput = errors.New("end of input")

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
	answer, err := m.input(prompt + " [y/N] ")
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

// choose lists items by number and returns the chosen ones.
func (m *menu) choose(items []string, multiple bool) ([]string, error) {
	for i, item := range items {
		fmt.Fprintf(m.out, "%d. %s\n", i+1, item)
	}
	prompt := "Number or Enter to cancel: "
	if multiple {
		prompt = "Numbers (space separated), all, or Enter to cancel: "
	}
	choice, err := m.input(prompt)
	choice = strings.ToLower(choice)
	if err != nil || choice == "" {
		return nil, err
	}
	if multiple && choice == "all" {
		return items, nil
	}
	fields := strings.Fields(choice)
	if !multiple && len(fields) != 1 {
		fmt.Fprintln(m.out, "Invalid selection.")
		return nil, nil
	}
	var chosen []string
	seen := map[string]bool{}
	for _, field := range fields {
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
		return nil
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
	return nil
}

func (m *menu) resources() {
	free, err := diskFree(m.ctl.Root)
	if err == nil {
		fmt.Fprintf(m.out, "Storage at %s: %.1f GiB free\n", m.ctl.Root, float64(free)/GiB)
	}
	for _, baseID := range hostBases() {
		fmt.Fprintf(m.out, "%s: %d GiB free space required to build\n", baseID, Bases[baseID].BuildGiB)
	}
	fmt.Fprintf(m.out, "Job clones require %d GiB free.\n", JobFreeGiB)
}

const menuOptions = `
1. Build missing images
2. Check for image updates
3. Refresh outdated images
4. Build or rebuild selected images
5. Connect to GitHub
6. Start controller
7. Stop controller after current job
8. View logs
9. View storage requirements
10. Upgrade home-ci to the newest release`

func runMenu(ctl *Controller) int {
	if !interactive() {
		fmt.Fprintln(os.Stderr, wrap(fmt.Sprintf("The menu needs an interactive terminal. Use %s for the commands.",
			command("--help"))))
		return 2
	}
	m := &menu{ctl: ctl, in: bufio.NewReader(os.Stdin), out: os.Stdout}
	err := m.loop()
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
	ctl := m.ctl
	online := false
	for {
		settings, err := loadRecord(filepath.Join(ctl.Root, "config.json"))
		if err != nil {
			return err
		}
		state := serviceState()
		github := "Not configured"
		if settingsGitHub(settings) != nil {
			github = "Configured"
		}
		fmt.Fprintf(m.out, "\nhome-ci\nController: %s | GitHub: %s\n", state, github)
		active := "None"
		var job activeJob
		if found, _ := loadJSON(ctl.ActiveFile, &job); found {
			active = job.Repo + " " + job.Label
		}
		if exists(ctl.DrainFile) {
			active += " | Drain requested"
		}
		fmt.Fprintln(m.out, "Active job: "+active)
		building := "None"
		var journal buildJournal
		if found, _ := loadJSON(ctl.BuildingFile, &journal); found {
			building = journal.Base
		}
		fmt.Fprintln(m.out, "Image build: "+building)
		free, _ := freeGiB(ctl.Root)
		fmt.Fprintf(m.out, "Free storage: %.1f GiB | Rebuilds: %s nights, 01:00-06:00\n", free,
			weekdays[ctl.Schedule.Night])
		if online {
			fmt.Fprintln(m.out, "Checking source metadata. No images are downloaded.")
		}
		rows, err := inspect(ctl, online)
		if err != nil {
			return err
		}
		online = false
		showImages(m.out, rows)
		fmt.Fprintln(m.out, "\n"+nextText(nextSteps(ctl, settings, state)))
		if runtime.GOOS == "darwin" {
			fmt.Fprintln(m.out, strings.Join(iosStatusLines(ctl.Root), "\n"))
		}
		fmt.Fprintln(m.out, menuOptions)
		if runtime.GOOS == "darwin" {
			fmt.Fprintln(m.out, "11. Set up iOS app deployment (experimental)")
		}
		fmt.Fprintln(m.out, "0. Exit")
		choice, err := m.input("Select: ")
		if err != nil {
			return err
		}
		switch choice {
		case "0":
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
			online = true
		case "3":
			fmt.Fprintln(m.out, "Checking source metadata. No images are downloaded.")
			checked, err := inspect(ctl, true)
			if err != nil {
				return err
			}
			showImages(m.out, checked)
			var due []string
			for _, row := range checked {
				if row.Due {
					due = append(due, row.BaseID)
				}
			}
			err = m.confirmBuild("refresh", due)
		case "4":
			var chosen []string
			if chosen, err = m.choose(hostBases(), true); err == nil {
				err = m.confirmBuild("refresh", chosen)
			}
		case "5":
			err = m.configureGitHub()
		case "6":
			launch("start")
		case "7":
			launch("stop")
		case "8":
			err = m.logs()
		case "9":
			m.resources()
		case "10":
			launch("upgrade", "--check")
			var upgradeNow bool
			if upgradeNow, err = m.yes("Upgrade to the newest release?"); upgradeNow {
				launch("upgrade")
			}
		case "11":
			if runtime.GOOS == "darwin" {
				launch("configure-ios")
			} else {
				fmt.Fprintln(m.out, "iOS deployment is available on the Mac host.")
			}
		default:
			fmt.Fprintln(m.out, "Invalid selection.")
		}
		if err != nil {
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
