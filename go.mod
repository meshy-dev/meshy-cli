module github.com/meshy-dev/meshy-cli

go 1.27.0

toolchain go1.27.5

require (
	github.com/meshy-dev/meshy-cli/apiv2 v0.0.0-00010101000000-000000000000
	github.com/spf13/cobra v1.10.2
	github.com/spf13/pflag v1.1.0
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.48.0
)

require github.com/inconshreveable/mousetrap v1.1.0 // indirect

// The apiv2 module lives in this repository and is built from it: a change
// to it and to the CLI land in one commit. It is tagged apiv2/v0.x.y on its
// own.
replace github.com/meshy-dev/meshy-cli/apiv2 => ./apiv2
