package cmd

import (
	"context"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/files"
	"github.com/meshy-dev/meshy-cli/internal/objprint"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// newMeshCommand is mesh, the local geometry helpers: no API, no
// credential, no network.
func newMeshCommand() *cobra.Command {
	group := &cobra.Command{Use: "mesh", Short: "Local mesh helpers (no API key required)"}
	group.AddCommand(newPreparePrintCommand())
	return group
}

// newPreparePrintCommand is mesh prepare-print, which turns a Meshy OBJ into
// a print-ready one as a streaming, never-overwriting command.
func newPreparePrintCommand() *cobra.Command {
	var (
		height, out           string
		inPlace, geometryOnly bool
	)
	cmd := &cobra.Command{
		Use:   "prepare-print <input>",
		Short: "Rotate a Y-up OBJ to Z-up, scale it and rest it on Z=0 for slicing",
		Long: "Rotate a Y-up OBJ to Z-up, scale it to --height-mm, centre XY and rest it on Z=0 for slicing.\n" +
			"Writes <stem>.print.obj beside the input unless -o, --output <file> names the target (a new file,\n" +
			"or an existing directory) or --in-place replaces the input. mtllib/texture dependencies are copied\n" +
			"when the output moves to another directory; a missing dependency is refused unless --geometry-only.\n" +
			"An existing file is never overwritten. With --workspace, the output and every copied dependency\n" +
			"must be inside it, and so must the input.",
		Example: "  meshy mesh prepare-print model.obj --height-mm 120\n" +
			"  meshy mesh prepare-print model.obj -o print/model.obj\n" +
			"  meshy mesh prepare-print model.obj --in-place",
		Args: cobra.ExactArgs(1),
	}
	f := cmd.Flags()
	f.StringVar(&height, "height-mm", "75", "target height in `mm`, finite and greater than 0")
	f.StringVarP(&out, flagOutput, "o", "", "write to this new `path`, or into this existing directory as <stem>.print.obj")
	f.BoolVar(&inPlace, "in-place", false, "replace the input file itself (temporary file and rename); cannot be combined with -o/--output")
	f.BoolVar(&geometryOnly, "geometry-only", false, "never copy MTL/texture dependencies; a missing dependency becomes a warning")
	cmd.RunE = RunE(func(_ context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		heightMM, ok := objprint.ParseNumber(height)
		if !ok {
			return nil, nil, output.Errorf(output.CodeUsage, "expected number, got '%s'", height)
		}
		outputGiven := cmd.Flags().Changed(flagOutput)
		if outputGiven && inPlace {
			return nil, nil, output.Errorf(output.CodeUsage, "--output/-o and --in-place are mutually exclusive: pick a new file or replace the input, not both")
		}
		workspace := inv.Globals.Workspace

		// Reads may follow a symbolic link at the input; an in-place
		// replacement may not (renaming over the link would put the bytes
		// somewhere else). Without --workspace the input's own directory is
		// the root, so a link pointing out of it is refused.
		inputAbs, err := filepath.Abs(args[0])
		if err != nil {
			return nil, nil, output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", args[0], err)
		}
		input, err := files.Within(inputAbs, rootOr(workspace, inputAbs), "input", !inPlace)
		if err != nil {
			return nil, nil, err
		}

		var outputPath string
		switch {
		case outputGiven:
			// -o "" is the working directory, as 0.8.8 read it.
			outAbs, err := filepath.Abs(out)
			if err != nil {
				return nil, nil, output.Errorf(output.CodeLocalIO, "cannot resolve %s: %v", out, err)
			}
			if outputPath, err = files.Within(outAbs, rootOr(workspace, outAbs), "--output", false); err != nil {
				return nil, nil, err
			}
		case !inPlace && workspace != "":
			if outputPath, err = files.Within(objprint.DefaultOutputPath(input), workspace, "output", false); err != nil {
				return nil, nil, err
			}
		}

		// The workspace, when given, is the root of the output and of every
		// copied dependency; without one the output's directory is.
		report, err := objprint.Prepare(input, objprint.Options{
			HeightMM:     heightMM,
			Output:       outputPath,
			InPlace:      inPlace,
			GeometryOnly: geometryOnly,
			Root:         workspace,
		})
		if err != nil {
			return nil, nil, err
		}
		return report, report.Warnings, nil
	})
	return cmd
}

// rootOr is the workspace, or the directory of path when there is none.
func rootOr(workspace, path string) string {
	if workspace != "" {
		return workspace
	}
	return filepath.Dir(path)
}
