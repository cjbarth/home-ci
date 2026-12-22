package homeci

// What a base build gives a guest, and the job disc, the same on every host.
//
// Linux bases read a cloud-init seed, Windows bases an answer-file seed, and
// every job VM a disc labelled HOMECI that holds job.txt. The job agents in
// guest read that disc at boot.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cjbarth/home-ci/guest"
)

// ubuntuRelease is the oldest Ubuntu LTS that still has standard support, so
// that programs built on it run on more distributions: a program needs the C
// library it was built against or a newer one. Move it to the next LTS when
// this one's standard support ends; for 22.04, that is April 2027
// (docs/releasing.md, Base versions).
const ubuntuRelease = "22.04"

const ubuntuReleases = "https://cloud-images.ubuntu.com/releases/" + ubuntuRelease + "/release/"

// genericProKey is Microsoft's published generic key: it selects the edition
// and installs, and does not activate.
const genericProKey = "VK7JG-NPHTM-C97JM-9MPGT-3V66T"

func guestFile(name string) ([]byte, error) { return guest.Files.ReadFile(name) }

// windowsPassword is a one-base password for the Windows runner account;
// Windows wants mixed classes.
func windowsPassword() string {
	b := make([]byte, 18)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b) + "Aa1!"
}

// ubuntuSource is the current cloud image of an architecture and its SHA-256.
func ubuntuSource(arch string) (Record, error) {
	image := fmt.Sprintf("ubuntu-%s-server-cloudimg-%s.img", ubuntuRelease, arch)
	sums, err := fetch(ubuntuReleases+"SHA256SUMS", 60*time.Second)
	if err != nil {
		return nil, err
	}
	pattern := regexp.MustCompile(`(?m)^([0-9a-f]{64}) \*?` + regexp.QuoteMeta(image) + `$`)
	match := pattern.FindSubmatch(bytes.ReplaceAll(sums, []byte("\r"), nil))
	if match == nil {
		return nil, fmt.Errorf("Ubuntu's SHA256SUMS does not list %s", image)
	}
	return Record{"source": ubuntuReleases + image, "sha256": string(match[1])}, nil
}

func ubuntuImage(cache, arch string) (string, Record, error) {
	source, err := ubuntuSource(arch)
	if err != nil {
		return "", nil, err
	}
	url := str(source, "source")
	file, err := download(url, filepath.Join(cache, path.Base(url)), str(source, "sha256"))
	return file, source, err
}

// Bake is what a base build adds to its image: the record of the tools and
// packages that jobs used, and the settings' setup scripts, in the order that
// they run.
type Bake struct {
	Tools   []string
	Scripts []Script
}

// Script is a setup script, with the name that the guest runs it by.
type Script struct {
	Name string
	Data []byte
}

// files are tools.txt, which the guest's bake-tools.sh reads, and the scripts.
func (b Bake) files() map[string][]byte {
	var tools strings.Builder
	for _, tool := range b.Tools {
		tools.WriteString(tool + "\n")
	}
	files := map[string][]byte{"tools.txt": []byte(tools.String())}
	for _, script := range b.Scripts {
		files[script.Name] = script.Data
	}
	return files
}

type cloudFile struct {
	Path        string `json:"path"`
	Permissions string `json:"permissions"`
	Encoding    string `json:"encoding"`
	Content     string `json:"content"`
}

// linuxUserData is the cloud-init config: write the guest scripts, run the
// base setup, power off.
func linuxUserData(bake Bake) ([]byte, error) {
	contents := map[string][]byte{}
	var names []string
	for _, name := range GuestFiles["linux"] {
		data, err := guestFile(name)
		if err != nil {
			return nil, err
		}
		contents[name] = data
		names = append(names, name)
	}
	extra := bake.files()
	for _, name := range sortedKeys(extra) {
		if _, ok := contents[name]; !ok {
			names = append(names, name)
		}
		contents[name] = extra[name]
	}
	files := make([]cloudFile, 0, len(names))
	for _, name := range names {
		files = append(files, cloudFile{"/var/lib/homeci/" + name, "0755", "b64",
			base64.StdEncoding.EncodeToString(contents[name])})
	}
	config := map[string]any{
		"users": []any{}, "ssh_pwauth": false, "package_update": false, "write_files": files,
		"runcmd": [][]string{{"bash", "-c", "bash /var/lib/homeci/linux-base.sh; systemctl poweroff"}},
	}
	// JSON is YAML, so cloud-init reads this as a cloud-config document.
	data, err := json.MarshalIndent(config, "", " ")
	if err != nil {
		return nil, err
	}
	return append([]byte("#cloud-config\n"), data...), nil
}

func linuxSeed(file, name string, bake Bake) (string, error) {
	userData, err := linuxUserData(bake)
	if err != nil {
		return "", err
	}
	return writeISO(file, "cidata", map[string][]byte{
		"meta-data": []byte(fmt.Sprintf("instance-id: %s\nlocal-hostname: homeci\n", name)),
		"user-data": userData,
	})
}

var placeholder = regexp.MustCompile(`@[A-Z_]+@`)

func xmlEscape(value string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(value))
	return b.String()
}

// windowsSeed is the files of the HOMECISEED disc. windows-base.ps1 installs
// every .inf in drivers.
func windowsSeed(arch, password, productKey string, bake Bake, shutdown bool, drivers map[string][]byte) (map[string][]byte, error) {
	raw, err := guestFile("autounattend.xml")
	if err != nil {
		return nil, err
	}
	answer := string(raw)
	for _, pair := range [][2]string{{"@ARCH@", arch}, {"@PASSWORD@", password}, {"@PRODUCT_KEY@", productKey},
		{"@IMAGE_NAME@", "Windows 11 Pro"}} {
		answer = strings.ReplaceAll(answer, pair[0], xmlEscape(pair[1]))
	}
	if placeholder.MatchString(answer) {
		return nil, fmt.Errorf("autounattend.xml has an unfilled placeholder")
	}
	files := map[string][]byte{}
	for name, data := range drivers {
		files[name] = data
	}
	for _, name := range GuestFiles["windows"] {
		if name == "autounattend.xml" {
			continue
		}
		data, err := guestFile(name)
		if err != nil {
			return nil, err
		}
		files[name] = data
	}
	flag := 0
	if shutdown {
		flag = 1
	}
	files["autounattend.xml"] = []byte(answer)
	files["base.txt"] = []byte(fmt.Sprintf("password=%s\nshutdown=%d\n", password, flag))
	for name, data := range bake.files() {
		files[name] = data
	}
	return files, nil
}

func jobDisc(file, job string) (string, error) {
	return writeISO(file, "HOMECI", map[string][]byte{"job.txt": []byte(job)})
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
