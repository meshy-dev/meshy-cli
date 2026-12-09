package inspect

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/meshy-dev/meshy-cli/internal/objprint"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// inspectOBJ measures an OBJ as mesh prepare-print reads it (the same
// vertex parsing and refusals), and the texture files its MTL files name,
// found inside its directory tree.
func inspectOBJ(ctx context.Context, path string) (*ModelFacts, []output.Warning, error) {
	f, abs, size, err := openModel(path)
	if err != nil {
		return nil, nil, err
	}
	f.Close()
	m, err := objprint.Measure(ctx, abs)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		// A problem with the file the caller named is a usage error, as
		// for every format inspect model reads.
		var e *output.Error
		if errors.As(err, &e) && e.Code == output.CodeValidation {
			return nil, nil, usage("%s is malformed (%s)", path, e.Message)
		}
		return nil, nil, usage("cannot read %s (%v)", path, err)
	}
	b := newBox()
	if m.Vertices > 0 {
		b.add(m.Min)
		b.add(m.Max)
	}
	t := Textures{Images: []Image{}}
	var warnings []output.Warning
	for _, tex := range m.Textures {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		ref := tex.Ref
		im := Image{URI: &ref, Location: ImageFile}
		why := ""
		if tex.Path == "" {
			// objprint's warning already says it is missing or outside.
			t.Images = append(t.Images, im)
			continue
		}
		if tf, err := os.Open(tex.Path); err != nil {
			why = fmt.Sprintf("cannot open %s (%s)", tex.Ref, errnoName(err))
		} else {
			if fi, err := tf.Stat(); err == nil {
				n := fi.Size()
				im.Bytes = &n
				if format, w, h, ok := imageSize(tf, n); ok {
					im.Format, im.Width, im.Height = &format, &w, &h
				} else {
					why = fmt.Sprintf("%s is not a PNG, JPEG, WebP or KTX2 image", tex.Ref)
				}
			}
			tf.Close()
		}
		if why != "" {
			warnings = append(warnings, output.Warning{Code: WarnImageUnmeasured, Message: why + "; its size is unknown"})
		}
		t.Images = append(t.Images, im)
	}
	// With an MTL file unread, neither how many textures there are nor the
	// largest is known; the ones found are still listed.
	if m.TexturesKnown {
		t.Count = ptr(len(t.Images))
		t.MaxDimension = maxDimension(t.Images)
	}
	facts, more, _ := unitless(abs, "obj", size, b, m.Triangles, int64(m.Vertices), t)
	return facts, append(append(append([]output.Warning{}, m.Warnings...), warnings...), more...), nil
}
