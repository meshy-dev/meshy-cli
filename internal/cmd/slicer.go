package cmd

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/slicer"
)

// slicerSpawn starts the process slicer open launches; nil starts it for
// real. Tests replace it, so no test opens a real slicer.
var slicerSpawn slicer.Spawner

// newSlicerCommand is the slicer group. Both commands are local: no API, no
// credential, no network. Neither takes -o, since neither writes a file.
func newSlicerCommand() *cobra.Command {
	group := &cobra.Command{
		Use:   "slicer",
		Short: "Detect installed slicers and open models in them (no API key required)",
		Long: "Detect installed slicers and open models in them. Local only: no API key, no network.\n\n" +
			"detect reports the registered slicers found on this machine (an empty list is a valid\n" +
			"answer); open launches only a registered, detected slicer at its detected path, with the\n" +
			"file as one argument, and reports launch_requested, which does not say the slicer\n" +
			"imported the file.",
	}
	group.AddCommand(newSlicerDetectCommand(), newSlicerOpenCommand())
	return group
}

func newSlicerDetectCommand() *cobra.Command {
	var names []string
	for _, s := range slicer.Registered() {
		names = append(names, s.Name)
	}
	return &cobra.Command{
		Use:   "detect",
		Short: "Detect installed slicers",
		Long: "Detect installed slicers (" + strings.Join(names, ", ") + ").\n" +
			"Local only; an empty list is a successful result. On Linux only the slicers with a known\n" +
			"executable are looked up on PATH; the others are listed under unsupported.",
		Example: "  meshy slicer detect",
		Args:    cobra.NoArgs,
		RunE: RunE(func(_ context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
			return slicer.Detect(slicer.HostEnv(inv.Getenv)), nil, nil
		}),
	}
}

func newSlicerOpenCommand() *cobra.Command {
	var name, file string
	c := &cobra.Command{
		Use:   "open --slicer <name> --file <path>",
		Short: "Open a model file in a detected slicer",
		Long: "Open a model file in a detected slicer. Launches the detected executable (macOS: open -a\n" +
			"<bundle>) with the file as a single argument and returns once the process started; it never\n" +
			"waits for the GUI to close. launch_requested in the result says the slicer was started, not\n" +
			"that it imported the file.",
		Example: "  meshy slicer open --slicer orca-slicer --file car.stl\n  meshy slicer open --slicer \"Bambu Studio\" --file car.3mf",
		Args:    cobra.NoArgs,
		RunE: RunE(func(_ context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
			launch, err := slicer.Open(file, name, slicer.OpenOptions{Env: slicer.HostEnv(inv.Getenv), Spawn: slicerSpawn})
			if err != nil {
				return nil, nil, err
			}
			return launch, nil, nil
		}),
	}
	c.Flags().StringVar(&name, "slicer", "", "registered slicer name or id (see: meshy slicer detect)")
	c.Flags().StringVar(&file, "file", "", "model file to open ("+strings.Join(slicer.LaunchableExtensions(), ", ")+")")
	_ = c.MarkFlagRequired("slicer")
	_ = c.MarkFlagRequired("file")
	return c
}
