// Command piececheck compares the changed files with the piece they belong to.
//
// In a pull request, the piece is the first word of the title, and other files
// must be declared in its text. Locally, the piece is the name of the branch, and
// the command only lists what will have to be declared.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/acentricai/projects/dev/pieces"
)

func main() {
	base := flag.String("base", "origin/main", "what the changes are compared with")
	flag.Parse()
	if err := run(*base); err != nil {
		fmt.Fprintln(os.Stderr, "piececheck:", err)
		os.Exit(1)
	}
}

func run(base string) error {
	title, text, pull, err := pullRequest()
	if err != nil {
		return err
	}
	if !pull {
		if title, err = git("branch", "--show-current"); err != nil {
			return err
		}
	}
	all, err := pieces.Load("docs/pieces")
	if err != nil {
		return err
	}
	name := regexp.MustCompile(`^[a-z-]*`).FindString(strings.TrimSpace(title))
	piece, ok := all[name]
	if !ok {
		const help = "docs/pieces has no %q. Start the title of the pull request with the piece, such as \"loop: recover after a crash\""
		if pull {
			return fmt.Errorf(help, name)
		}
		fmt.Printf("piececheck: nothing checked, "+help+"\n", name)
		return nil
	}
	changed, err := git("diff", "--name-only", "--no-renames", base+"...HEAD")
	if err != nil {
		return err
	}
	if !pull {
		more, err := git("ls-files", "--modified", "--deleted", "--others", "--exclude-standard")
		if err != nil {
			return err
		}
		changed += "\n" + more
	}
	files := strings.Fields(changed)
	slices.Sort(files)
	outside := piece.Outside(slices.Compact(files), text)
	if len(outside) == 0 {
		return nil
	}
	list := strings.Join(outside, "\n  ")
	if pull {
		return fmt.Errorf("these files do not belong to %s. Leave them alone, or declare them in the text of the pull request with a line \"Outside: `path` because …\":\n  %s", name, list)
	}
	fmt.Printf("piececheck: not part of %s, so the pull request must declare them:\n  %s\n", name, list)
	return nil
}

func git(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	if exit := new(exec.ExitError); errors.As(err, &exit) {
		return "", fmt.Errorf("git %s: %s", args[0], exit.Stderr)
	}
	return strings.TrimSpace(string(out)), err
}

// pullRequest reads the event that GitHub gives to a workflow.
func pullRequest() (title, text string, ok bool, err error) {
	if os.Getenv("GITHUB_EVENT_NAME") != "pull_request" {
		return "", "", false, nil
	}
	data, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH"))
	if err != nil {
		return "", "", false, err
	}
	var event struct {
		PullRequest struct{ Title, Body string } `json:"pull_request"`
	}
	err = json.Unmarshal(data, &event)
	return event.PullRequest.Title, event.PullRequest.Body, true, err
}
