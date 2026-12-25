package cmd

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/operations"
	"github.com/meshy-dev/meshy-cli/internal/output"
	"github.com/meshy-dev/meshy-cli/internal/version"
)

func newOperationsCommand() *cobra.Command {
	group := &cobra.Command{
		Use:   "operations",
		Short: "The local journal of create requests: list, show, resolve",
		Long: "Every create command is journaled before it is sent, under operations/ in MESHY_STATE_DIR when it is\n" +
			"set, else in the configuration directory (a POST through meshy api is not). Run these commands with\n" +
			"the same MESHY_STATE_DIR as the create.\n" +
			"When its outcome is unknown (submission_unknown, exit 10), find the task with the list command the\n" +
			"error's recovery names (meshy tasks list, or the stage's list for creative-lab), run with the same\n" +
			"--profile or --api-key-file as the create, and the same MESHY_API_KEY when the create took its key\n" +
			"from there (no flag carries it), and record what you found with meshy operations resolve;\n" +
			"its --help says when a task that is not in the list may be released. Until you are sure, leave the\n" +
			"operation as it is and do not create again.\n" +
			"Local only: no credential, no request.",
	}
	group.AddCommand(newOperationsListCommand(), newOperationsShowCommand(), newOperationsResolveCommand())
	return group
}

func operationsStore(inv *Invocation) (*operations.Store, error) {
	dir, err := operations.Dir(inv.Getenv)
	if err != nil {
		return nil, output.Errorf(output.CodeLocalIO, "cannot locate the operations journal: %v", err)
	}
	return &operations.Store{Root: dir, PID: os.Getpid(), CLIVersion: version.Version}, nil
}

func newOperationsListCommand() *cobra.Command {
	var state string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the journaled creates, oldest first",
		Args:  cobra.NoArgs,
	}
	names := make([]string, len(operations.States))
	for i, s := range operations.States {
		names[i] = string(s)
	}
	cmd.Flags().StringVar(&state, "state", "", "only records in this state: "+strings.Join(names, ", "))
	cmd.RunE = RunE(func(_ context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		if state != "" && !slices.Contains(names, state) {
			return nil, nil, output.Errorf(output.CodeUsage, "invalid --state %q: expected one of %s", state, strings.Join(names, ", "))
		}
		store, err := operationsStore(inv)
		if err != nil {
			return nil, nil, err
		}
		records, unreadable, err := store.List()
		if err != nil {
			return nil, nil, err
		}
		if state != "" {
			records = slices.DeleteFunc(records, func(r operations.Record) bool { return string(r.State) != state })
		}
		var warnings []output.Warning
		for _, path := range unreadable {
			warnings = append(warnings, output.Warning{Code: "journal_record_unreadable", Message: "skipped " + path + ": not a readable operation record"})
		}
		return map[string]any{"root": store.Root, "operations": records}, warnings, nil
	})
	return cmd
}

func newOperationsShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <operation-id>",
		Short: "Show one journaled create",
		Args:  cobra.ExactArgs(1),
		RunE: RunE(func(_ context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
			store, err := operationsStore(inv)
			if err != nil {
				return nil, nil, err
			}
			rec, err := store.Read(args[0])
			if err != nil {
				return nil, nil, err
			}
			return map[string]any{"root": store.Root, "operation": rec}, nil, nil
		}),
	}
}

func newOperationsResolveCommand() *cobra.Command {
	var taskID string
	var notCreated, force bool
	cmd := &cobra.Command{
		Use:   "resolve <operation-id> (--task-id <id> | --not-created)",
		Short: "Record how a create whose outcome was unknown turned out",
		Long: "Close out a started or unknown create after looking for its task in the list the error named,\n" +
			"read with the create's own credential (the same --profile or --api-key-file, and the same\n" +
			"MESHY_API_KEY when the create took its key from there, since no flag carries it):\n" +
			"--task-id when the task is there (a replay of the --operation-id then returns it without\n" +
			"creating again). --not-created only if, several minutes after the create was sent, a fresh look\n" +
			"at the list, paged back (--page-num) past that time, still shows no such task (the same\n" +
			"--operation-id then submits again): a miss right away proves nothing, since the server may still\n" +
			"be creating it. While you cannot tell, leave the operation as it is and do not create again.",
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "the server created this task for the operation")
	cmd.Flags().BoolVar(&notCreated, "not-created", false, "the server created no task; release the operation id")
	cmd.Flags().BoolVar(&force, "force", false, "resolve a started operation although the process that started it still appears to run")
	cmd.RunE = RunE(func(_ context.Context, inv *Invocation, args []string) (any, []output.Warning, error) {
		hasTask := cmd.Flags().Changed("task-id")
		if hasTask == notCreated {
			return nil, nil, output.Errorf(output.CodeUsage, "pass exactly one of --task-id <id> or --not-created")
		}
		taskID = strings.TrimSpace(taskID)
		if hasTask && taskID == "" {
			return nil, nil, output.Errorf(output.CodeUsage, "--task-id needs a task id")
		}
		store, err := operationsStore(inv)
		if err != nil {
			return nil, nil, err
		}
		res, err := store.Resolve(args[0], taskID, force)
		if err != nil {
			return nil, nil, err
		}
		return res, nil, nil
	})
	return cmd
}
