package api

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func TestOwnerAvatar(t *testing.T) {
	s := projectFixture(t)
	for pattern, h := range Owner(s.db, s.log, s.group) {
		s.mux.HandleFunc(pattern, h)
	}
	const path = "/v1/owner"
	var current api.Owner
	s.request(t, "GET", path, "", nil, 200, &current)
	var img bytes.Buffer
	check(t, png.Encode(&img, image.NewGray(image.Rect(0, 0, 256, 256))))
	data := append(img.Bytes(), "metadata"...)
	for _, bad := range []api.NewAvatar{{}, {Gradient: new(-1)}, {Gradient: new(6)}, {Picture: data, Gradient: new(0)}, {Picture: []byte("not a png")}} {
		s.request(t, "PATCH", path, "", api.EditOwner{Revision: current.Revision, Avatar: &bad}, 400, nil)
	}
	var saved api.Owner
	s.request(t, "PATCH", path, "", api.EditOwner{Revision: current.Revision, Name: new("Owner"), Timezone: new("Asia/Kolkata"), Avatar: &api.NewAvatar{Picture: data}}, 200, &saved)
	if saved.Revision <= current.Revision || saved.Avatar.Picture == "" || saved.Avatar.Gradient != nil {
		t.Fatal("expected a new owner picture")
	}
	change := api.EditOwner{Revision: current.Revision, Avatar: &api.NewAvatar{Gradient: new(2)}}
	s.request(t, "PATCH", path, "", change, 409, nil)
	raw := s.request(t, "GET", saved.Avatar.Picture, "", nil, 200, nil)
	if bytes.Contains(raw, []byte("metadata")) {
		t.Fatal("preserved untrusted metadata")
	}
	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	var renamed api.Owner
	s.request(t, "PATCH", path, "", api.EditOwner{Revision: saved.Revision, Name: new("Owner renamed")}, 200, &renamed)
	if renamed.Avatar.Picture != saved.Avatar.Picture {
		t.Fatal("an unrelated edit changed the picture")
	}
	s.request(t, "GET", saved.Avatar.Picture, "", nil, 200, nil)
	var p api.Project
	s.request(t, "POST", "/v1/projects", "inherit-zone", s.in, 200, &p)
	if p.Timezone != saved.Timezone {
		t.Fatal("did not inherit owner's timezone")
	}
	change.Revision = renamed.Revision
	var gradient api.Owner
	s.request(t, "PATCH", path, "", change, 200, &gradient)
	if gradient.Name != renamed.Name || gradient.Timezone != "Asia/Kolkata" || gradient.Avatar.Picture != "" || gradient.Avatar.Gradient == nil || *gradient.Avatar.Gradient != 2 {
		t.Fatal("gradient did not replace only the picture")
	}
	s.request(t, "GET", saved.Avatar.Picture, "", nil, 404, nil)
}
