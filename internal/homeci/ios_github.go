package homeci

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Check the same repository boundary as the runner controller. An explicitly
// named public repository must also be in public_repositories.
func (g *GitHub) iosRepository(r IOSDeployment) error {
	if err := r.validate(); err != nil {
		return err
	}
	owner := repoOwner(r.Repo)
	if !slices.Contains(g.Owners, owner) {
		return fmt.Errorf("home-ci does not serve account %s", owner)
	}
	served, _, err := g.Reach(owner)
	if err != nil {
		return err
	}
	for _, repo := range served {
		if strings.EqualFold(repo, r.Repo) {
			return nil
		}
	}
	return fmt.Errorf("home-ci does not serve repository %s", r.Repo)
}

type iosWorkflow struct {
	Name     string
	Filename string
}

// Use the same Actions read permission as artifact downloads.
func (g *GitHub) iosWorkflows(repo string) ([]iosWorkflow, error) {
	items, err := g.pages(repoOwner(repo), "/repos/"+repo+"/actions/workflows?", "workflows")
	if err != nil {
		return nil, err
	}
	workflows, err := decodeAll[struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}](items)
	if err != nil {
		return nil, err
	}
	var choices []iosWorkflow
	seen := map[string]bool{}
	for _, workflow := range workflows {
		name, ok := strings.CutPrefix(workflow.Path, ".github/workflows/")
		if ok && iosWorkflowPattern.MatchString(name) && !seen[name] {
			seen[name] = true
			choices = append(choices, iosWorkflow{strings.Join(strings.Fields(workflow.Name), " "), name})
		}
	}
	slices.SortFunc(choices, func(a, b iosWorkflow) int {
		return strings.Compare(a.Filename, b.Filename)
	})
	return choices, nil
}

func (g *GitHub) iosRunArtifacts(r IOSDeployment, run iosRun) ([]iosArtifact, error) {
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts?", r.Repo, run.ID)
	items, err := g.pages(repoOwner(r.Repo), path, "artifacts")
	if err != nil {
		return nil, err
	}
	artifacts, err := decodeAll[iosArtifact](items)
	if err != nil {
		return nil, err
	}
	var available []iosArtifact
	for _, a := range artifacts {
		if !a.Expired && a.Name != "" && !strings.ContainsAny(a.Name, "\r\n\t|") {
			available = append(available, a)
		}
	}
	slices.SortFunc(available, func(a, b iosArtifact) int {
		return strings.Compare(a.Name, b.Name)
	})
	return available, nil
}

// LatestIOSRun selects only successful push or manual runs on the selected
// branch of the selected repository. In particular, a pull_request_target or
// workflow_run can have the right head branch but originate from a fork.
func (g *GitHub) LatestIOSRun(r IOSDeployment) (iosRun, error) {
	if err := g.iosRepository(r); err != nil {
		return iosRun{}, err
	}
	var latest iosRun
	for _, event := range []string{"push", "workflow_dispatch"} {
		path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?branch=%s&status=success&event=%s&per_page=1",
			r.Repo, url.PathEscape(r.Workflow), url.QueryEscape(r.Branch), event)
		var answer struct {
			Runs []struct {
				iosRun
				HeadBranch     string `json:"head_branch"`
				Status         string `json:"status"`
				Conclusion     string `json:"conclusion"`
				Event          string `json:"event"`
				HeadRepository *struct {
					FullName string `json:"full_name"`
				} `json:"head_repository"`
				Repository struct {
					FullName string `json:"full_name"`
				} `json:"repository"`
			} `json:"workflow_runs"`
		}
		if err := g.api(repoOwner(r.Repo), "GET", path, nil, nil, true, &answer); err != nil {
			return iosRun{}, err
		}
		for _, run := range answer.Runs {
			if run.ID <= 0 || run.Number <= 0 || run.Attempt <= 0 || run.HeadRepository == nil ||
				!strings.EqualFold(run.HeadRepository.FullName, r.Repo) || !strings.EqualFold(run.Repository.FullName, r.Repo) ||
				run.HeadBranch != r.Branch || run.Event != event || run.Status != "completed" || run.Conclusion != "success" {
				continue
			}
			if _, err := time.Parse(time.RFC3339, run.CreatedAt); err != nil {
				continue
			}
			if run.iosRun.newerThan(latest) {
				latest = run.iosRun
			}
		}
	}
	return latest, nil
}

func (g *GitHub) IOSArtifact(r IOSDeployment, run iosRun) (iosArtifact, error) {
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts?name=%s&", r.Repo, run.ID, url.QueryEscape(r.Artifact))
	items, err := g.pages(repoOwner(r.Repo), path, "artifacts")
	if err != nil {
		return iosArtifact{}, err
	}
	artifacts, err := decodeAll[iosArtifact](items)
	if err != nil {
		return iosArtifact{}, err
	}
	var chosen iosArtifact
	for _, a := range artifacts {
		if a.Name != r.Artifact || a.Expired {
			continue
		}
		if chosen.ID != 0 {
			return iosArtifact{}, fmt.Errorf("more than one artifact named %s in run %d", r.Artifact, run.ID)
		}
		chosen = a
	}
	if chosen.ID <= 0 {
		return iosArtifact{}, fmt.Errorf("no unexpired artifact named %s in run %d; check the upload-artifact step", r.Artifact, run.ID)
	}
	if chosen.Size <= 0 || chosen.Size > iosMaxArchive {
		return iosArtifact{}, fmt.Errorf("artifact %s is empty or larger than 512 MiB", r.Artifact)
	}
	return chosen, nil
}

func (g *GitHub) DownloadIOSArtifact(r IOSDeployment, artifact iosArtifact) ([]byte, error) {
	// Do not use archive_download_url supplied by a response. Get the ZIP
	// from the API; sendHTTP strips Authorization from the storage redirect.
	token, err := g.Token(repoOwner(r.Repo))
	if err != nil {
		return nil, err
	}
	return g.send("GET", fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", r.Repo, artifact.ID), token, nil, nil, "")
}
