package codex

import (
	"net/http"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestSettingsCrash(t *testing.T) {
	url := fixtureEndpoint(t, func(w http.ResponseWriter, _ *http.Request, in inference) { emit(w, 250, call("read")) })
	adaptertest.SettingsCrash(t, request("managed"), url, func(t *testing.T, home, url string) adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home}}, url)
	})
}
