// Package assets holds the files the CLI ships inside its binary.
package assets

import _ "embed"

// ViewerEnv is the lighting environment of meshy view's page: Poly Haven's
// "Decor Shop" (CC0), 512×256, desaturated, as meshy-cli 0.8.8 ships it.
//
//go:embed viewer-env.hdr
var ViewerEnv []byte
