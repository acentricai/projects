package adaptertest

import (
	"bytes"
	"image"
	"image/color"
	"image/png"

	"github.com/acentricai/projects/core/internal/provider"
)

// Swatches supplies synthetic visual context with no filesystem or network access.
func Swatches(second bool) provider.Image {
	colors := []color.RGBA{{0, 0, 255, 255}, {255, 255, 0, 255}, {255, 0, 0, 255}, {0, 255, 0, 255}}
	if second {
		colors = colors[2:]
	}
	pixels := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for y := range 256 {
		for x := range 256 {
			pixels.SetRGBA(x, y, colors[x/128])
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, pixels); err != nil {
		panic(err)
	}
	return provider.Image{MIMEType: "image/png", Data: b.Bytes()}
}
