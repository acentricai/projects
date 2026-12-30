package auth

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// The output is that of Claude Code in Agent SDK 0.3.355.
func TestClaudeIncompleteCode(t *testing.T) {
	const script = `
echo "If the browser didn't open, visit:"
echo "https://claude.ai/oauth/authorize?state=1"
printf 'Paste code here if prompted > '
while read -r code; do
	case $code in
	*'#'*) exit 0 ;;
	*) echo "That doesn't look like the full code. Copy all of it, including the # in the middle." ;;
	esac
done
exit 1`
	life, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c, err := Login(life, "claude", exec.CommandContext(life, "sh", "-c", script), func(context.Context) (provider.Account, error) {
		return provider.Account{ID: "a"}, nil
	})
	defer c.Cleanup()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := c.Finish(life, provider.SignInInput{Code: "half"}); !errors.Is(err, provider.ErrSignInInput) {
			t.Fatal(err)
		}
	}
	if a, err := c.Finish(life, provider.SignInInput{Code: "half#half"}); err != nil || a.ID != "a" {
		t.Fatal(a, err)
	}
}
