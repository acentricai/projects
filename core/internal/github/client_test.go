package github

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDeviceChallengeBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var expires int
		var url string
		g := service(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/login/device/code" {
				fmt.Fprintf(w, `{"verification_uri":%q,"user_code":"code","device_code":"private","interval":0,"expires_in":%d}`, url, expires)
				return
			}
			fmt.Fprint(w, `{"error":"expired_token"}`)
		})
		for _, c := range []struct {
			expiry int
			suffix string
			valid  bool
		}{{0, "", false}, {3601, "", false}, {120, "/extra", false}, {1, "", true}, {3600, "", true}} {
			expires = c.expiry
			url = "https://github.com/login/device" + c.suffix
			must(t, g.Start(t.Context(), "client", ""))
			synctest.Wait()
			login := settings(t, g).Login
			if login == nil || (login.Status == "waiting") != c.valid {
				t.Fatal("wrong challenge status", c)
			}
			if c.valid {
				time.Sleep(time.Second)
				synctest.Wait()
				if login := settings(t, g).Login; login == nil || login.Problem != "expired" {
					t.Fatal("not marked expired")
				}
			}
		}
	})
}

func TestAvatar(t *testing.T) {
	ctx := t.Context()
	var body string
	g := service(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.String() != "https://avatars.githubusercontent.com/u/42?s=128" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected avatar request")
		}
		if body == "redirect" {
			http.Redirect(w, r, "https://example.org", http.StatusFound)
			return
		}
		fmt.Fprint(w, body)
	})
	for _, url := range []string{"http://avatars.githubusercontent.com/u/42", "https://avatars.githubusercontent.com.evil.test/u/42", "https://wrong@avatars.githubusercontent.com/u/42"} {
		_, _, _ = g.picture(ctx, url)
	}
	for _, content := range []string{"GIF89a", "\xff\xd8\xff", "\x89PNG\r\n\x1a\n", "RIFF0000WEBPVP8 "} {
		body = content
		_, version, err := g.picture(ctx, "https://avatars.githubusercontent.com/u/42?s=1")
		if err != nil || version == "" {
			t.Fatal("rejected image", err)
		}
	}
	for _, content := range []string{"redirect", "<svg/>", "GIF89a" + strings.Repeat("a", maxPicture)} {
		body = content
		if _, _, err := g.picture(ctx, "https://avatars.githubusercontent.com/u/42"); err == nil {
			t.Fatal("accepted unsafe picture")
		}
	}
}
