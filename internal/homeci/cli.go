package homeci

// The commands, their help, and how an error reaches the owner.

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// usageError is a mistake in how a command was typed: it ends with exit
// status 2 and no hint about logs.
type usageError struct{ message string }

func (e *usageError) Error() string { return e.message }

func usage(format string, args ...any) error { return &usageError{fmt.Sprintf(format, args...)} }

// exitCode ends a command with a status, after it printed what happened.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

const description = `home-ci runs the GitHub Actions jobs of your repositories on this host, each
in a new VM that is deleted after the job (README.md).`

func epilog() string {
	steps := []string{"Start here, on each host:",
		"  1. " + command("create-app"),
		"     Make the GitHub App and install it on your repositories. Takes minutes. On another host, copy the " +
			"App's key file there and run configure-github instead.",
		"  2. " + command("install"),
		"     Build this host's images and start the controller. The first build takes hours.",
		"  3. In a workflow, ask for an image by its label, for example:",
		"     runs-on: home-ci-ubuntu-x64",
		"",
		"With no command, home-ci opens its menu. Add --help after a command for its options."}
	for i, step := range steps {
		if strings.HasPrefix(step, "  ") {
			steps[i] = hang(step, 5)
		} else {
			steps[i] = wrap(step)
		}
	}
	return strings.Join(steps, "\n")
}

// repeated is a flag that can be given more than once.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, ",") }

func (r *repeated) Set(value string) error {
	*r = append(*r, value)
	return nil
}

// options are the options of every command.
type options struct {
	action                     string
	debug                      bool
	bases                      []string
	json, public, yes, check   bool
	organization, name         string
	appID, privateKey, to      string
	owners, publicRepositories repeated
	publicGiven                bool
}

type commandSpec struct {
	name, summary, arguments string
	flags                    func(*flag.FlagSet, *options)
}

func imagesHelp() string {
	images := strings.Join(hostBases(), ", ")
	if images == "" {
		images = "this host's images"
	}
	return "only these images; default: all of " + images
}

// commands are in the order that the help lists them; serve, which the boot
// service runs, is not listed.
var commands = []commandSpec{
	{"create-app", "make the GitHub App with GitHub's form and install it on your repositories; start here", "",
		func(f *flag.FlagSet, o *options) {
			f.StringVar(&o.organization, "organization", "", "make the App in this organization; default: your personal account")
			f.StringVar(&o.name, "name", "", "the App's name, unique on GitHub; GitHub's form can change it; default: "+
				"home-ci- and 6 random characters")
			f.BoolVar(&o.public, "public", false, "let other accounts install it, so one App serves your account and others")
			f.Var(&o.owners, "owner", "another account or organization to serve, whose owner installs the App; needs "+
				"--public. Repeat for more")
		}},
	{"install", "build the images that this host is missing, then start the controller", "[IMAGE ...]", nil},
	{"status", "show the controller, the images, the current job and what to do next", "",
		func(f *flag.FlagSet, o *options) { f.BoolVar(&o.json, "json", false, "everything, as JSON") }},
	{"menu", "open the menu; the default with no command", "", nil},
	{"start", "start the controller; it also starts at boot", "", nil},
	{"stop", "stop the controller after its current job", "", nil},
	{"check-updates", "check whether the images have newer sources, without downloading them", "", nil},
	{"refresh", "rebuild images now, from the newest sources", "[IMAGE ...]", nil},
	{"refresh-due", "rebuild the images whose sources are newer; the controller also does this at night", "", nil},
	{"configure-github", "use an existing GitHub App on this host, or change the accounts that it serves", "",
		func(f *flag.FlagSet, o *options) {
			f.StringVar(&o.appID, "app-id", "", "the App's ID, from its settings page; default: this host's App")
			f.StringVar(&o.privateKey, "private-key", "", "the App's private key file (.pem); default: this host's key")
			f.Var(&o.owners, "owner", "an account or organization whose jobs this host runs; repeat for each (required)")
			f.Var(&o.publicRepositories, "public-repository", "a public repository whose jobs to run, "+
				"after reading docs/security.md; repeat for each; default: the ones this host has")
		}},
	{"configure-ios", "set up or remove automatic iOS deployment on a Mac", "", nil},
	{"upgrade", "download a release of home-ci and install it", "",
		func(f *flag.FlagSet, o *options) {
			f.StringVar(&o.to, "to", "", "stable, edge or a release tag vX.Y.Z; default: the newest release of this program's channel")
			f.BoolVar(&o.check, "check", false, "only show the installed and selected release")
		}},
	{"uninstall", "remove the boot service, the images and the downloads; keep the settings", "",
		func(f *flag.FlagSet, o *options) { f.BoolVar(&o.yes, "yes", false, "do not ask first") }},
	{"serve", "", "", nil},
}

func findCommand(name string) *commandSpec {
	for i := range commands {
		if commands[i].name == name {
			return &commands[i]
		}
	}
	return nil
}

func mainHelp(out io.Writer) {
	fmt.Fprintf(out, "%s\n\n%s\n\nCommands:\n", hang("usage: "+command()+" [--version] [--debug] COMMAND ...", 7),
		description)
	for _, spec := range commands {
		if spec.summary != "" {
			fmt.Fprintln(out, hang(fmt.Sprintf("  %-18s %s", spec.name, spec.summary), 21))
		}
	}
	fmt.Fprintf(out, "\nOptions:\n  --version          show the version\n"+
		"  --debug            show where an error happened\n\n%s\n", epilog())
}

func commandFlags(spec *commandSpec, o *options) *flag.FlagSet {
	set := flag.NewFlagSet(spec.name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	if spec.flags != nil {
		spec.flags(set, o)
	}
	set.Usage = func() {}
	return set
}

// placeholders name the value of each option in the help.
var placeholders = map[string]string{"organization": "ORG", "name": "NAME", "owner": "ACCOUNT", "app-id": "ID",
	"private-key": "FILE", "public-repository": "OWNER/NAME", "to": "TAG"}

func optionName(f *flag.Flag) string {
	if placeholder := placeholders[f.Name]; placeholder != "" {
		return "--" + f.Name + " " + placeholder
	}
	return "--" + f.Name
}

func commandHelp(out io.Writer, spec *commandSpec) {
	set := commandFlags(spec, &options{})
	line := command(spec.name)
	set.VisitAll(func(f *flag.Flag) { line += " [" + optionName(f) + "]" })
	if spec.arguments != "" {
		line += " " + spec.arguments
	}
	fmt.Fprintf(out, "%s\n\n%s.\n", hang("usage: "+line, 7), wrap(strings.ToUpper(spec.summary[:1])+spec.summary[1:]))
	if spec.arguments != "" {
		fmt.Fprintf(out, "\nArguments:\n%s\n", hang("  IMAGE  "+imagesHelp(), 9))
	}
	first := true
	set.VisitAll(func(f *flag.Flag) {
		if first {
			fmt.Fprintln(out, "\nOptions:")
			first = false
		}
		text := f.Usage
		if f.DefValue != "" && f.DefValue != "false" && !strings.Contains(text, "default:") {
			text += "; default: " + f.DefValue
		}
		fmt.Fprintln(out, hang(fmt.Sprintf("  %-31s %s", optionName(f), text), 34))
	})
}

// parse reads the command line: nil options when it showed help or the
// version.
func parse(args []string, out io.Writer) (*options, error) {
	o := &options{}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "--debug":
			o.debug = true
		case "--version":
			fmt.Fprintln(out, "home-ci "+version())
			return nil, nil
		case "-h", "--help":
			mainHelp(out)
			return nil, nil
		default:
			return nil, usage("unknown option %s. Run %s for the commands", args[0], command("--help"))
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return nil, usage("name a command. Run %s for the commands", command("--help"))
	}
	if args[0] == "help" {
		if len(args) > 1 {
			if spec := findCommand(args[1]); spec != nil && spec.summary != "" {
				commandHelp(out, spec)
				return nil, nil
			}
		}
		mainHelp(out)
		return nil, nil
	}
	spec := findCommand(args[0])
	if spec == nil {
		return nil, usage("%s is not a command. Run %s for the commands", args[0], command("--help"))
	}
	o.action = spec.name
	set := commandFlags(spec, o)
	rest := args[1:]
	// Options and images can come in any order, as people type them.
	var positional []string
	for len(rest) > 0 {
		if err := set.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				if spec.summary == "" {
					mainHelp(out)
				} else {
					commandHelp(out, spec)
				}
				return nil, nil
			}
			return nil, usage("%s: %v. Run %s for its options", spec.name, err, command(spec.name, "--help"))
		}
		rest = set.Args()
		if len(rest) > 0 {
			positional = append(positional, rest[0])
			rest = rest[1:]
		}
	}
	set.Visit(func(f *flag.Flag) {
		if f.Name == "public-repository" {
			o.publicGiven = true
		}
	})
	if len(positional) > 0 && spec.arguments == "" {
		return nil, usage("%s takes no arguments, not %s. Run %s for its options", spec.name,
			strings.Join(positional, " "), command(spec.name, "--help"))
	}
	o.bases = positional
	if spec.name == "configure-github" && len(o.owners) == 0 {
		return nil, usage("configure-github needs --owner ACCOUNT, once for each account or organization whose "+
			"jobs this host runs. Run %s for its options", command("configure-github", "--help"))
	}
	return o, nil
}

// --- interrupts --------------------------------------------------------------------

var (
	interruptMu      sync.Mutex
	interruptCleanup func()
	childRunning     bool
)

// onInterrupt sets what Ctrl+C undoes before home-ci stops; nil for nothing.
func onInterrupt(cleanup func()) {
	interruptMu.Lock()
	interruptCleanup = cleanup
	interruptMu.Unlock()
}

var interruptsOnce sync.Once

func handleInterrupts() {
	interruptsOnce.Do(watchInterrupts)
}

func watchInterrupts() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	go func() {
		for range signals {
			interruptMu.Lock()
			child, cleanup := childRunning, interruptCleanup
			interruptMu.Unlock()
			// A command of the menu gets the same Ctrl+C, and stops itself.
			if child {
				continue
			}
			if cleanup != nil {
				cleanup()
			}
			fmt.Fprintln(os.Stderr, "\nStopped.")
			os.Exit(130)
		}
	}()
}

// --- main --------------------------------------------------------------------------

// Main runs home-ci with its arguments and returns its exit status.
func Main(args []string) (code int) {
	// Started from File Explorer, home-ci has a window of its own, which
	// closes when it ends.
	if ownWindow() {
		if !isAdmin() {
			if err := elevate(args); err == nil {
				return 0
			}
			fmt.Println(wrap("home-ci needs administrator rights. Start it again and choose Yes when Windows " +
				"asks, or open Terminal (Admin) and run it there."))
			waitToClose()
			return 1
		}
		defer func() {
			if code != 0 {
				waitToClose()
			}
		}()
	}
	if runtime.GOOS == "darwin" {
		// For a shell whose profile does not add Homebrew yet.
		os.Setenv("PATH", os.Getenv("PATH")+":/opt/homebrew/bin:/opt/homebrew/sbin")
	}
	if len(args) == 0 && interactive() {
		args = []string{"menu"}
	}
	o, err := parse(args, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, wrap("home-ci: "+err.Error()))
		return 2
	}
	if o == nil {
		return 0
	}
	handleInterrupts()
	code, err = runCommand(o)
	if err == nil {
		return code
	}
	var exit exitCode
	if errors.As(err, &exit) {
		return int(exit)
	}
	var usageErr *usageError
	if errors.As(err, &usageErr) {
		fmt.Fprintln(os.Stderr, wrap("home-ci: "+usageErr.message))
		return 2
	}
	fmt.Fprintln(os.Stderr, wrap("home-ci: "+sentence(err.Error())))
	if o.debug {
		fmt.Fprintf(os.Stderr, "%+v\n", err)
	} else if o.action != "serve" {
		fmt.Fprintln(os.Stderr, wrap(fmt.Sprintf("Add --debug before the command to see more. The logs are in %s.",
			filepath.Join(stateRoot(), "logs"))))
	}
	return 1
}

// sentence starts an error with a capital, as the messages read, unless it
// starts with a name such as home-ci or qemu-img.
// waitToClose keeps home-ci's own window open until the person has read it.
func waitToClose() {
	fmt.Print("\nPress Enter to close this window.")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

func sentence(text string) string {
	word, _, _ := strings.Cut(text, " ")
	if word == "" || strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") != "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

func backendsFor(root string, settings Record) map[string]Backend {
	section := func(name string) Record {
		value, _ := settings[name].(map[string]any)
		return value
	}
	backends := map[string]Backend{}
	for _, name := range HostBackends() {
		switch name {
		case "hyperv":
			backends[name] = NewHyperV(root, section("hyperv"))
		case "tart":
			backends[name] = NewTart(root, section("tart"))
		case "qemu":
			backends[name] = NewQemu(root, section("qemu"))
		}
	}
	return backends
}

// githubFor is the GitHub client of the settings; nil, with a warning, when
// they are incomplete.
func githubFor(settings Record) *GitHub {
	github := settingsGitHub(settings)
	if github == nil {
		return nil
	}
	owners := stringList(github["owners"])
	if len(owners) == 0 {
		// Settings of a version that served one repository.
		logWarn("The GitHub settings name no account or organization: run %s",
			command("configure-github", "--owner", "ACCOUNT"))
		return nil
	}
	key, err := os.ReadFile(str(github, "key"))
	if err != nil {
		logWarn("The GitHub App's key file %s is missing: run %s", str(github, "key"),
			command("configure-github", "--private-key", "FILE", "--owner", "ACCOUNT"))
		return nil
	}
	client, err := NewGitHub(str(github, "app_id"), key, owners, stringList(github["public_repositories"]), nil)
	if err != nil {
		logWarn("The GitHub App's key file %s is not usable: %v", str(github, "key"), err)
		return nil
	}
	return client
}

func requireAdmin() error {
	if runtime.GOOS == "windows" {
		if !isAdmin() {
			return errors.New("run this in a terminal opened as administrator: right-click the Start button and " +
				"choose Terminal (Admin)")
		}
	} else if isAdmin() {
		// The VMs and the key belong to the user the boot service runs as;
		// the steps that need root ask sudo for it.
		return errors.New("run this as your own user, not with sudo")
	}
	return nil
}

func withControllerLock(ctl *Controller, work func() error) error {
	if err := ctl.DrainAndLock(); err != nil {
		return err
	}
	onInterrupt(ctl.Release)
	defer func() {
		onInterrupt(nil)
		ctl.Release()
	}()
	return work()
}

// existingInstallImages checks the images themselves, not just their records.
func existingInstallImages(ctl *Controller, requested []string) (bool, error) {
	if ctl.GitHub == nil {
		return false, nil
	}
	if len(requested) == 0 {
		requested = hostBases()
	}
	if len(requested) == 0 {
		return false, nil
	}
	bases, err := ctl.BaseRecords()
	if err != nil {
		return false, err
	}
	for _, id := range requested {
		if !slices.Contains(hostBases(), id) || bases[id] == nil {
			return false, nil
		}
		backend, err := ctl.Backend(id)
		if err != nil {
			return false, nil
		}
		if ok, err := backend.BaseOK(bases[id]); err != nil || !ok {
			// The normal install prepares the host tools and repairs a
			// missing base.
			return false, nil
		}
	}
	return true, nil
}

// Authorization must succeed before a running controller is stopped.
// If service installation fails, try to start the existing service.
func reinstallController(ctl *Controller, authorize func() (func(), error), install func(string) error, start func() error) error {
	done, err := authorize()
	if err != nil {
		return err
	}
	defer done()
	fmt.Println("Updating only the controller. Existing images stay in place.")
	if err := withControllerLock(ctl, func() error { return nil }); err != nil {
		return err
	}
	if err := install(ctl.Root); err != nil {
		if startErr := start(); startErr != nil {
			return errors.Join(err, fmt.Errorf("the controller could not restart: %w; run %s", startErr, command("start")))
		}
		return fmt.Errorf("controller installation failed, but the controller restarted: %w", err)
	}
	if err := start(); err != nil {
		return fmt.Errorf("the controller could not start: %w; run %s", err, command("start"))
	}
	return nil
}

func build(ctl *Controller, bases []string, refresh bool) ([]string, error) {
	var failed []string
	err := withControllerLock(ctl, func() error {
		for _, baseID := range bases {
			if err := ctl.Build(baseID, refresh); err != nil {
				logError("%s base failed: %v", baseID, err)
				failed = append(failed, baseID)
			}
		}
		return nil
	})
	return failed, err
}

// Keep the old App available until its last runner has finished and been
// cleaned up. A non-host can create an App without stopping a controller.
func applyGitHubConfiguration(ctl *Controller, change func() error) error {
	if ctl == nil {
		return change()
	}
	wasRunning := serviceRunning(serviceState())
	err := withControllerLock(ctl, func() error {
		if exists(ctl.ActiveFile) {
			return errors.New("a job still needs recovery; wait for the controller to clean it up before changing GitHub settings")
		}
		return change()
	})
	if err != nil && wasRunning {
		return errors.Join(err, startService())
	}
	return err
}

// keep is what uninstall keeps in the state folder: what the owner set up,
// and the logs.
var keep = map[string]bool{"config.json": true, "github-app.pem": true, "logs": true}

func uninstall(ctl *Controller, yes bool) (int, error) {
	if !yes {
		if !interactive() {
			return 2, usage("add --yes to uninstall without a question")
		}
		bases, err := ctl.BaseRecords()
		if err != nil {
			return 1, err
		}
		names := strings.Join(sortedKeys(bases), ", ")
		if names == "" {
			names = "none"
		}
		fmt.Printf("This stops the controller after its current job, removes its boot service, and deletes the "+
			"bases (%s), their VMs and the downloads in %s.\n", names, ctl.Root)
		fmt.Print("Uninstall home-ci from this host? [y/N] ")
		var answer string
		fmt.Scanln(&answer)
		if !strings.EqualFold(strings.TrimSpace(answer), "y") {
			return 1, nil
		}
	}
	if err := ctl.DrainAndLock(); err != nil {
		return 1, err
	}
	err := uninstallService()
	if err == nil {
		err = ctl.RemoveAll()
	}
	ctl.Release()
	if err != nil {
		return 1, err
	}
	entries, err := os.ReadDir(ctl.Root)
	if err != nil {
		return 1, err
	}
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		path := filepath.Join(ctl.Root, entry.Name())
		// Published bases and their parts are read-only.
		filepath.Walk(path, func(file string, info os.FileInfo, err error) error {
			if err == nil {
				os.Chmod(file, info.Mode().Perm()|0o200)
			}
			return nil
		})
		if err := os.RemoveAll(path); err != nil {
			return 1, err
		}
	}
	fmt.Printf("home-ci is uninstalled. %s keeps the settings, the App key and the logs: delete it to remove them. "+
		"If no host uses the GitHub App, uninstall it in GitHub's settings.\n", ctl.Root)
	return 0, nil
}

// openBrowser shows an address, and opens it in a browser where it can.
func openBrowser(address string) {
	fmt.Println("  " + address)
	fmt.Println("  (If no browser opens, open that address in a browser on this machine.)")
	openURL(address)
}

// installationWaiter waits until the App is installed on owner, so that the
// next step can say what it reaches.
type installationWaiter struct {
	sleep   func(time.Duration)
	clock   func() time.Time
	minutes int
}

// tokener is the part of GitHub that the wait reads.
type tokener interface {
	Token(owner string) (string, error)
}

func (w installationWaiter) wait(github tokener, owner string, out io.Writer) bool {
	fmt.Fprintln(out, "Waiting for the installation (Ctrl+C to skip)...")
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)
	interruptMu.Lock()
	childRunning = true // Ctrl+C skips the wait, instead of stopping home-ci.
	interruptMu.Unlock()
	defer func() {
		interruptMu.Lock()
		childRunning = false
		interruptMu.Unlock()
	}()
	deadline := w.clock().Add(time.Duration(w.minutes) * time.Minute)
	for {
		_, err := github.Token(owner)
		var notInstalled *NotInstalledError
		if !errors.As(err, &notInstalled) {
			if err != nil {
				fmt.Fprintf(out, "The installation is not readable: %v. Once the App is installed, %s shows it.\n",
					err, command("status"))
				return false
			}
			return true
		}
		if w.clock().After(deadline) {
			fmt.Fprintf(out, "The App is not installed on %s yet. Once it is, %s shows it.\n", owner, command("status"))
			return false
		}
		select {
		case <-stop:
			fmt.Fprintf(out, "\nSkipped. Once the App is installed, %s shows it.\n", command("status"))
			return false
		default:
		}
		w.sleep(5 * time.Second)
	}
}

var waitForInstallation = func(github *GitHub, owner string) bool {
	return installationWaiter{time.Sleep, time.Now, 15}.wait(github, owner, os.Stdout)
}

// reacher is the part of GitHub that reportReach reads.
type reacher interface {
	Reach(owner string) ([]string, []string, error)
}

// reportReach says which repositories the hosts serve for each account, and
// why any are left out.
func reportReach(github reacher, owners []string, out io.Writer) {
	var lines []string
	for _, owner := range owners {
		served, public, err := github.Reach(owner)
		var notInstalled *NotInstalledError
		switch {
		case errors.As(err, &notInstalled) && notInstalled.InstallURL != "":
			lines = append(lines, fmt.Sprintf("%s: the App is not installed yet. The owner of %s installs it at "+
				"%s", owner, owner, notInstalled.InstallURL))
			continue
		case err != nil:
			lines = append(lines, fmt.Sprintf("%s: %v", owner, err))
			continue
		}
		line := fmt.Sprintf("%s: %s", owner, count(len(served), "repository", "repositories"))
		if len(served) > 0 {
			line += ": " + strings.Join(served, ", ")
		} else {
			line += ". Select repositories in the App's installation."
		}
		if len(public) > 0 {
			line += fmt.Sprintf(". Left out because they are public: %s. Read docs/security.md before you add "+
				"them with configure-github --public-repository.", strings.Join(public, ", "))
		}
		lines = append(lines, line)
	}
	fmt.Fprintln(out, "\n"+section("Repositories")+"\n")
	fmt.Fprintln(out, items(false, lines...))
}

func unique(values []string) []string {
	var result []string
	for _, value := range values {
		if !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

// browserOpener is openBrowser; tests replace it.
var browserOpener = openBrowser

// createAppStep makes the GitHub App; tests replace it.
var createAppStep = createApp

func runCreateApp(o *options, root string, settings Record, settingsFile string, ctl *Controller) (*GitHub, error) {
	others := []string(o.owners)
	if len(others) > 0 && !o.public {
		return nil, usage("a private App installs only on the account that owns it. Add --public to serve %s too",
			strings.Join(others, ", "))
	}
	name := o.name
	if name == "" {
		// GitHub App names are unique on all of GitHub, and home-ci alone is
		// taken.
		name = fmt.Sprintf("home-ci-%06x", rand.IntN(1<<24))
	}
	made, err := createAppStep(o.organization, name, o.public, nil, browserOpener, 30*time.Minute)
	if err != nil {
		return nil, err
	}
	stored := filepath.Join(root, "github-app.pem")
	owner := made.Owner.Login
	owners := unique(append([]string{owner}, others...))
	github := settingsGitHub(settings)
	if github == nil {
		github = Record{}
	}
	client, err := NewGitHub(fmt.Sprint(made.ID), []byte(made.PEM), owners, stringList(github["public_repositories"]), nil)
	if err != nil {
		return nil, err
	}
	if err := applyGitHubConfiguration(ctl, func() error {
		if err := os.WriteFile(stored, []byte(made.PEM), 0o600); err != nil {
			return err
		}
		if err := secureKey(stored); err != nil {
			return err
		}
		github["app_id"], github["key"], github["owners"] = fmt.Sprint(made.ID), stored, owners
		settings["github"] = github
		return saveJSON(settingsFile, settings)
	}); err != nil {
		return nil, err
	}
	fmt.Println("\n" + section("The App is made") + "\n")
	fmt.Println(items(false, fmt.Sprintf("Name: %s (App ID %d), on %s", made.Slug, made.ID, owner),
		"Key: for this computer only, in "+stored+", which only administrators can read"))
	install := made.HTMLURL + "/installations/new"
	fmt.Println("\n" + section("Install it on "+owner) + "\n")
	fmt.Println(wrap("Select the repositories whose jobs to run, then Install:"))
	browserOpener(install)
	if client != nil && waitForInstallation(client, owner) {
		reportReach(client, []string{owner}, os.Stdout)
	}
	if len(others) > 0 {
		fmt.Println("\n" + section("Send this link to the owner of "+strings.Join(others, " and ")) + "\n")
		fmt.Println("  " + install)
		fmt.Println("\nTell them first:")
		fmt.Println(items(false, "Their jobs, pull requests too, run on your computers.",
			"The App gets Administration (write) on the repositories that they select: with its key, you can "+
				"change their settings and collaborators, and delete them."))
	}
	next := []string{"configure-github", "--app-id", fmt.Sprint(made.ID), "--private-key", "FILE"}
	for _, name := range owners {
		next = append(next, "--owner", name)
	}
	fmt.Println("\n" + section("Your other computers") + "\n")
	where := "On each of your other computers that runs home-ci:"
	if ctl == nil {
		where = "This computer does not run jobs. On each computer that does:"
	}
	settingsPage := "https://github.com/settings/apps/" + made.Slug
	if o.organization != "" {
		settingsPage = fmt.Sprintf("https://github.com/organizations/%s/settings/apps/%s", o.organization, made.Slug)
	}
	fmt.Println(where)
	fmt.Println(items(true, "Open the App's settings in a browser there: "+settingsPage,
		"Select Credentials, then the Key pairs tab, and make a new key. The browser downloads a key for "+
			"that computer.",
		"In home-ci's menu there, choose 3, then 1, and answer y.",
		fmt.Sprintf("Enter the App ID %d, the downloaded key file, and these accounts: %s", made.ID,
			strings.Join(owners, " "))))
	fmt.Println("\n" + wrap("Each computer has its own key. Never copy a key to another computer or send it to "+
		"anyone: with it, they get a token for every account that the App is installed on. To shut out a "+
		"computer, delete its key on that page."))
	fmt.Println("\n" + wrap("Or run there: "+command(next...)))
	return client, nil
}

// lookUpApp reads a public App's record from GitHub; tests replace it.
var lookUpApp = func(name string) ([]byte, error) {
	return fetch(githubAPI+"/apps/"+url.PathEscape(name), time.Minute)
}

// appIDFor is the ID of an App, given its ID or, for a public App, its name
// as its page shows it.
func appIDFor(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil
	}
	if _, err := strconv.ParseInt(text, 10, 64); err == nil {
		return text, nil
	}
	var app struct {
		ID int64 `json:"id"`
	}
	data, err := lookUpApp(text)
	if err != nil || json.Unmarshal(data, &app) != nil || app.ID == 0 {
		return "", usage("%s is not an App ID. The App ID is the number at the top of the App's General page", text)
	}
	return fmt.Sprint(app.ID), nil
}

func runConfigureGitHub(o *options, root string, settings Record, settingsFile string, ctl *Controller) (*GitHub, error) {
	current := settingsGitHub(settings)
	if current == nil {
		current = Record{}
	}
	appID := o.appID
	if appID == "" {
		appID = str(current, "app_id")
	}
	appID, err := appIDFor(appID)
	if err != nil {
		return nil, err
	}
	keyPath := o.privateKey
	if keyPath == "" {
		keyPath = str(current, "key")
	}
	if appID == "" || keyPath == "" {
		return nil, usage("name the App with --app-id ID and --private-key FILE. The App's settings page shows its " +
			"ID, and its Credentials, Key pairs tab makes a key for this host")
	}
	keyPath = expandUser(keyPath)
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, usage("the private key file %s does not exist", keyPath)
	}
	public := stringList(current["public_repositories"])
	if o.publicGiven {
		public = o.publicRepositories
	}
	client, err := NewGitHub(appID, key, o.owners, public, nil)
	if err != nil {
		return nil, err
	}
	described, err := client.App() // A wrong ID or key fails here, before anything is stored.
	if err != nil {
		return nil, err
	}
	stored := filepath.Join(root, "github-app.pem")
	if err := applyGitHubConfiguration(ctl, func() error {
		if !sameFile(keyPath, stored) {
			if err := os.WriteFile(stored, key, 0o600); err != nil {
				return err
			}
		}
		if err := secureKey(stored); err != nil {
			return err
		}
		current["app_id"], current["key"], current["owners"] = appID, stored, []string(o.owners)
		if len(public) > 0 {
			current["public_repositories"] = public
		} else {
			delete(current, "public_repositories")
		}
		settings["github"] = current
		return saveJSON(settingsFile, settings)
	}); err != nil {
		return nil, err
	}
	fmt.Println("\n" + section("Connected to GitHub") + "\n")
	fmt.Println(items(false, fmt.Sprintf("App: %s (App ID %s)", str(described, "slug"), appID),
		"Accounts: "+strings.Join(o.owners, ", ")))
	reportReach(client, client.Owners, os.Stdout)
	return client, nil
}

func settingsLabels(settings Record) (map[string][]string, error) {
	extra := map[string][]string{}
	if raw, ok := settings["labels"].(map[string]any); ok {
		for name, images := range raw {
			extra[name] = stringList(images)
		}
	}
	return Labels(extra)
}

// settingsSchedule reads "refresh": {"week": 0-4, "night": 0-6}.
func settingsSchedule(settings Record) (Schedule, error) {
	raw, _ := settings["refresh"].(map[string]any)
	week, night := num(raw, "week"), num(raw, "night")
	if week != float64(int(week)) || week < 0 || week >= RefreshSlots ||
		night != float64(int(night)) || night < 0 || night > 6 {
		return Schedule{}, fmt.Errorf(`"refresh" in config.json needs "week" from 0 to %d and "night" from 0 `+
			"(Monday) to 6 (Sunday)", RefreshSlots-1)
	}
	return Schedule{Week: int(week), Night: int(night)}, nil
}

// pickSchedule gives a host without a rebuild schedule a random one.
func pickSchedule(settings Record) bool {
	if settings["refresh"] != nil {
		return false
	}
	settings["refresh"] = map[string]any{"week": rand.IntN(RefreshSlots), "night": rand.IntN(7)}
	return true
}

func settingsSetup(settings Record) map[string][]string {
	setup := map[string][]string{}
	if raw, ok := settings["setup"].(map[string]any); ok {
		for image, scripts := range raw {
			setup[image] = stringList(scripts)
		}
	}
	return setup
}

// stateRoot is StateRoot; tests replace it.
var stateRoot = StateRoot

// hostBackends is backendsFor; tests replace it.
var hostBackends = backendsFor

func runCommand(o *options) (int, error) {
	root := stateRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return 1, err
	}
	logs := map[string]string{"serve": "controller.log", "install": "provisioning.log", "refresh": "provisioning.log",
		"refresh-due": "provisioning.log"}
	logFile := ""
	if name, ok := logs[o.action]; ok {
		logFile = filepath.Join(root, "logs", name)
	}
	if err := setupLogging(logFile); err != nil {
		return 1, err
	}
	settingsFile := filepath.Join(root, "config.json")
	settings, err := loadRecord(settingsFile)
	if err != nil {
		return 1, err
	}
	if settings == nil {
		settings = Record{}
	}
	backends := hostBackends(root, settings)
	if len(backends) == 0 && o.action == "create-app" {
		// Any computer with a browser can make the App, for example when the
		// hosts are reached over SSH; the hosts then use its key.
		_, err := runCreateApp(o, root, settings, settingsFile, nil)
		return 0, err
	}
	if len(backends) == 0 {
		return 1, errors.New("home-ci runs on a Windows 11 Pro, Enterprise or Education PC with Hyper-V, or on an " +
			"Apple silicon Mac with macOS 26 or later; this host is neither (README.md, Get started)")
	}
	labels, err := settingsLabels(settings)
	if err != nil {
		return 1, err
	}
	var hub Hub
	client := githubFor(settings)
	if client != nil {
		hub = client
	}
	ctl, err := NewController(root, hub, backends, labels, stringList(settings["first"]), settingsSetup(settings))
	if err != nil {
		return 1, err
	}
	if ctl.Schedule, err = settingsSchedule(settings); err != nil {
		return 1, err
	}

	switch o.action {
	case "serve":
		if ctl.GitHub == nil {
			return 1, fmt.Errorf("set up GitHub first: %s, or %s with the App of another host", command("create-app"),
				command("configure-github"))
		}
		if runtime.GOOS == "darwin" && client != nil {
			ctl.IOS = &iosDeployer{Root: root, GitHub: client, Installer: xtoolInstaller{Binary: iosBinary(root)}, Clock: time.Now}
		}
		return 0, ctl.Serve()
	case "status":
		return 0, status(ctl, settings, o.json)
	}
	if err := requireAdmin(); err != nil {
		return 1, err
	}
	if o.action == "menu" {
		return runMenu(ctl), nil
	}
	if o.action == "configure-ios" {
		if runtime.GOOS != "darwin" {
			return 1, errors.New("iOS deployment is available on the Mac host")
		}
		if !interactive() {
			return 1, errors.New("configure-ios needs an interactive terminal")
		}
		if err := secureRoot(root); err != nil {
			return 1, err
		}
		err := newMenu(ctl).configureIOS(client)
		if errors.Is(err, errEndOfInput) {
			return 0, nil
		}
		return 0, err
	}
	// Upgrades from older programs call install with the existing image
	// names. With all requested images present, only the controller needs
	// installation; do not update the hypervisors or rebuild anything.
	if o.action == "install" {
		ready, err := existingInstallImages(ctl, o.bases)
		if err != nil {
			return 1, err
		}
		if ready {
			if err := secureRoot(root); err != nil {
				return 1, err
			}
			if err := reinstallController(ctl, authorizeController, installService, startService); err != nil {
				return 1, err
			}
			fmt.Println("\n" + items(false, "The controller runs at boot and is running now."))
			fmt.Println("\n" + nextText(nextSteps(ctl, settings, serviceState())))
			return 0, nil
		}
	}
	// These build images or check their sources, with the host's tools.
	switch o.action {
	case "install", "refresh", "refresh-due", "check-updates":
		ready, err := prepareHost(o.action != "check-updates")
		if err != nil {
			return 1, err
		}
		if !ready {
			return restartExit, nil
		}
	}
	switch o.action {
	case "check-updates":
		rows, err := inspect(ctl, true)
		if err != nil {
			return 1, err
		}
		showImages(os.Stdout, rows)
		for _, row := range rows {
			if row.CheckFailed {
				return 1, nil
			}
		}
		return 0, nil
	case "upgrade":
		return upgrade(ctl, o.to, o.check)
	case "uninstall":
		return uninstall(ctl, o.yes)
	}
	if err := secureRoot(root); err != nil {
		return 1, err
	}
	switch o.action {
	case "stop":
		if err := os.WriteFile(ctl.DrainFile, nil, 0o644); err != nil {
			return 1, err
		}
		fmt.Printf("The controller stops after its current job. To start it again: %s\n", command("start"))
		return 0, nil
	case "start":
		if err := ensureControllerInstalled(ctl, serviceState(), installService); err != nil {
			return 1, err
		}
		if err := removeFile(ctl.DrainFile); err != nil {
			return 1, err
		}
		if err := startService(); err != nil {
			return 1, err
		}
		fmt.Println("The controller is running.")
		return 0, nil
	}

	if o.action == "install" && pickSchedule(settings) {
		if err := saveJSON(settingsFile, settings); err != nil {
			return 1, err
		}
		if ctl.Schedule, err = settingsSchedule(settings); err != nil {
			return 1, err
		}
	}

	var failed []string
	checkFailed := false
	switch o.action {
	case "create-app":
		made, err := runCreateApp(o, root, settings, settingsFile, ctl)
		if err != nil {
			return 1, err
		}
		if made != nil {
			ctl.GitHub = made
		}
	case "configure-github":
		made, err := runConfigureGitHub(o, root, settings, settingsFile, ctl)
		if err != nil {
			return 1, err
		}
		ctl.GitHub = made
	default:
		var bases []string
		if o.action == "refresh-due" {
			rows, err := inspect(ctl, true)
			if err != nil {
				return 1, err
			}
			showImages(os.Stdout, rows)
			for _, row := range rows {
				checkFailed = checkFailed || row.CheckFailed
				if row.Due {
					bases = append(bases, row.BaseID)
				}
			}
			if len(bases) == 0 {
				fmt.Println("No image has newer sources.")
			}
		} else {
			var unknown []string
			for _, baseID := range o.bases {
				if !slices.Contains(hostBases(), baseID) {
					unknown = append(unknown, baseID)
				}
			}
			if len(unknown) > 0 {
				return 2, usage("not an image of this host: %s. This host builds %s", strings.Join(unknown, ", "),
					strings.Join(hostBases(), ", "))
			}
			bases = o.bases
			if len(bases) == 0 {
				bases = hostBases()
			}
		}
		if len(bases) > 0 {
			if failed, err = build(ctl, bases, o.action != "install"); err != nil {
				return 1, err
			}
		}
		if len(failed) > 0 {
			logError("These images failed to build: %s. The old image of each, if any, still serves its jobs; the "+
				"build's log is in %s", strings.Join(failed, ", "), filepath.Join(root, "logs"))
		}
	}

	published, err := ctl.BaseRecords()
	if err != nil {
		return 1, err
	}
	if len(published) > 0 {
		fmt.Println("\n" + section("This host") + "\n")
		fmt.Println(items(false, "Images: "+strings.Join(sortedKeys(published), ", ")))
	}
	if len(published) > 0 && ctl.GitHub != nil {
		if err := installService(root); err != nil {
			return 1, err
		}
		if err := startService(); err != nil {
			return 1, err
		}
		fmt.Println(items(false, "The controller runs at boot and is running now."))
	}
	fmt.Println("\n" + nextText(nextSteps(ctl, settings, serviceState())))
	if len(failed) > 0 || checkFailed {
		return 1, nil
	}
	return 0, nil
}

func status(ctl *Controller, settings Record, asJSON bool) error {
	free, err := freeGiB(ctl.Root)
	if err != nil {
		return err
	}
	if !asJSON {
		fmt.Println(statusText(ctl, settings, serviceState(), version(), installedVersion(ctl.Root), free))
		return nil
	}
	bases, err := ctl.BaseRecords()
	if err != nil {
		return err
	}
	tools, err := ctl.Tools()
	if err != nil {
		return err
	}
	due, err := ctl.ScheduledBases()
	if err != nil {
		return err
	}
	if due == nil {
		due = []string{}
	}
	active, _ := loadRecord(ctl.ActiveFile)
	building, _ := loadRecord(ctl.BuildingFile)
	var installed any
	if text := installedVersion(ctl.Root); text != "" {
		installed = text
	}
	report := map[string]any{
		"version": version(), "installed_version": installed, "bases": bases, "active_job": active,
		"active_base_build": building, "tools": tools,
		"refresh":            map[string]any{"week": ctl.Schedule.Week, "night": weekdays[ctl.Schedule.Night]},
		"scheduled_rebuilds": due, "service": serviceState(), "github_configured": ctl.GitHub != nil,
		"free_gib": float64(int(free*10+0.5)) / 10, "drain_requested": exists(ctl.DrainFile),
	}
	if runtime.GOOS == "darwin" {
		rules, err := readIOSRules(ctl.Root)
		if err != nil {
			return err
		}
		states, err := readIOSStatus(ctl.Root)
		if err != nil {
			return err
		}
		deployments := make([]map[string]any, 0, len(rules))
		for _, r := range rules {
			deployments = append(deployments, map[string]any{"rule": r, "status": states[r.key()]})
		}
		report["ios_deployments"] = deployments
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}
