package homeci

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
)

// LabelPrefix starts the label of each image: a job asks for an image with
// home-ci-<image>. The settings file can add labels that other images serve
// (Labels).
const LabelPrefix = "home-ci-"

// Base is an image: the system it runs, and the host backend that builds it.
type Base struct {
	OS          string
	Arch        string
	Backend     string
	BuildGiB    int
	RefreshSlot int
}

// Bases are the images, in the order that a host builds them.
var Bases = map[string]Base{
	"ubuntu-x64":    {"linux", "x64", "hyperv", 30, 0},
	"windows-x64":   {"windows", "x64", "hyperv", 90, 2},
	"ubuntu-arm64":  {"linux", "arm64", "tart", 30, 3},
	"macos-arm64":   {"macos", "arm64", "tart", 100, 4},
	"windows-arm64": {"windows", "arm64", "qemu", 90, 1},
}

// BaseOrder is the order of Bases, as the settings and the docs list them.
var BaseOrder = []string{"ubuntu-x64", "windows-x64", "ubuntu-arm64", "macos-arm64", "windows-arm64"}

// GuestFiles are the files of the guest package that each system's base gets.
var GuestFiles = map[string][]string{
	"linux":   {"linux-base.sh", "bake-tools.sh", "homeci-status.sh", "job-agent.sh", "homeci-job.service"},
	"macos":   {"macos-base.sh", "bake-tools.sh", "homeci-status.sh", "job-agent.sh"},
	"windows": {"autounattend.xml", "windows-base.ps1", "bake-tools.sh", "homeci-status.ps1", "job-agent.ps1"},
}

const (
	// JobFreeGiB is the free space a job clone may grow into before the
	// controller starts it.
	JobFreeGiB          = 15
	PollSeconds         = 30
	RefreshSlots        = 5
	RefreshRetrySeconds = 6 * 3600
	// IdleSeconds: a runner that has not taken a job by then was started for a
	// job that went away (a cancelled run). It is deregistered and its VM
	// discarded.
	IdleSeconds = 15 * 60
)

// MaintenanceHour reports whether a due rebuild may start in this host-local
// hour, when the host has no queued job: a rebuild holds the host for hours.
func MaintenanceHour(hour int) bool { return hour >= 1 && hour < 6 }

// Labels returns each runner label and the images that can run its jobs,
// preferred first. Every image has its own label. The settings' "labels" add
// more, for example {"ci": ["ubuntu-x64", "ubuntu-arm64"]} for a job that
// either Ubuntu image can run.
func Labels(extra map[string][]string) (map[string][]string, error) {
	result := map[string][]string{}
	for name := range Bases {
		result[LabelPrefix+name] = []string{name}
	}
	names := make([]string, 0, len(extra))
	for name := range extra {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		images := extra[name]
		for _, image := range images {
			if _, ok := Bases[image]; !ok {
				return nil, fmt.Errorf("the label %s must name images of %s, not %v", name, strings.Join(BaseOrder, ", "), images)
			}
		}
		if len(images) == 0 {
			return nil, fmt.Errorf("the label %s must name images of %s, not %v", name, strings.Join(BaseOrder, ", "), images)
		}
		result[name] = slices.Clone(images)
	}
	return result, nil
}

// HostBackends are the backends that this host runs.
func HostBackends() []string {
	switch {
	case runtime.GOOS == "windows":
		return []string{"hyperv"}
	case runtime.GOOS == "darwin" && runtime.GOARCH == "arm64":
		return []string{"tart", "qemu"}
	}
	return nil
}

// HostBases are the images that this host builds.
func HostBases() []string {
	served := HostBackends()
	var result []string
	for _, name := range BaseOrder {
		if slices.Contains(served, Bases[name].Backend) {
			result = append(result, name)
		}
	}
	return result
}

// StateRoot is the folder of the host's settings, images and logs.
func StateRoot() string {
	if runtime.GOOS == "windows" {
		data := os.Getenv("ProgramData")
		if data == "" {
			data = `C:\ProgramData`
		}
		return filepath.Join(data, "HomeCI")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".home-ci")
}
