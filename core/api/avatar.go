package api

// Avatar is a gradient or a picture. Exactly one is set.
type Avatar struct {
	Gradient *int   `json:"gradient,omitempty"` // 0 to 5.
	Picture  string `json:"picture,omitempty"`  // The address of a PNG. A new picture has a new address.
}

// NewAvatar has either a gradient or a picture.
type NewAvatar struct {
	Gradient *int   `json:"gradient,omitempty"` // 0 to 5.
	Picture  []byte `json:"picture,omitempty"`  // A PNG of 256×256 pixels and up to 320 KiB.
}
