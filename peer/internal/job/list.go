// Package job has the jobs that a peer can order. Each one is code with fixed input
// fields, and it only reads public pages. So a job can run a second time after a
// crash.
package job

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"github.com/cortexobscura/orca-bridges/core/strict"
)

// The names of the jobs.
const (
	ReleaseNotes = "release-notes"
	CheckPR      = "check-pr"
)

const (
	maxCap = 100 // the highest cap for a day
	// anyPublic is the one value of check-pr that is not a name.
	anyPublic = "*"
)

// List is the job list for one peer: what this peer may order. The zero value allows
// nothing.
type List map[string]Allowed

// Allowed has the exact values for one job.
type Allowed struct {
	// Repos has names such as owner/name. For check-pr it can be "*" alone, which is
	// each public repository.
	Repos []string `json:"repos"`
	// Day is how many orders of this job count in a day.
	Day int `json:"a_day"`
}

var repoForm = regexp.MustCompile(`^` + ownerPart + `/` + namePart + `$`)

const (
	ownerPart = `[A-Za-z0-9][A-Za-z0-9-]{0,38}`
	namePart  = `[A-Za-z0-9._-]{1,100}`
)

// LoadList reads the job list. After an error, the list allows nothing. Only the
// owner changes the file, and nobody else may be able to.
func LoadList(path string) (List, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the job list must be a file that only you can read: run chmod 600 on it")
	}
	raw, err := strict.ReadFile(path, "the job list", 64<<10)
	if err != nil {
		return nil, err
	}
	return parseList(raw)
}

func parseList(raw []byte) (List, error) {
	var file struct {
		Jobs List `json:"jobs"`
	}
	if err := strict.Decode(raw, &file); err != nil {
		return nil, fmt.Errorf("the job list: %w", err)
	}
	if file.Jobs == nil {
		return nil, errors.New(`the job list has no "jobs"`)
	}
	for name, a := range file.Jobs {
		if name != ReleaseNotes && name != CheckPR {
			return nil, fmt.Errorf("the job list: there is no job %q", name)
		}
		if a.Day < 1 || a.Day > maxCap {
			return nil, fmt.Errorf(`the job list: "a_day" of %s must be from 1 to %d`, name, maxCap)
		}
		if name == CheckPR && slices.Equal(a.Repos, []string{anyPublic}) {
			continue
		}
		if len(a.Repos) == 0 {
			return nil, fmt.Errorf(`the job list: "repos" of %s is empty`, name)
		}
		for i, repo := range a.Repos {
			if !validRepo(repo) || slices.Contains(a.Repos[:i], repo) {
				return nil, fmt.Errorf("the job list: %q of %s is not the name of a repository, or is there two times", repo, name)
			}
		}
	}
	return file.Jobs, nil
}

func validRepo(repo string) bool {
	return repoForm.MatchString(repo) && !dotsAlone.MatchString(repo)
}

// dotsAlone finds a name that is a step in a path and no repository.
var dotsAlone = regexp.MustCompile(`/\.+$`)
