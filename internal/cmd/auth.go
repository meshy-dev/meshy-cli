package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/meshy-dev/meshy-cli/internal/auth"
	"github.com/meshy-dev/meshy-cli/internal/output"
)

// Auth is the credential resolution of this invocation: the environment,
// --profile and --api-key-file, with one keyring for the whole run.
func (inv *Invocation) Auth() *auth.Resolver {
	if inv.auth == nil {
		inv.auth = auth.NewResolver(inv.Getenv, inv.Globals.Profile, inv.Globals.APIKeyFile)
		inv.auth.Keyring.Log = inv.Log
	}
	return inv.auth
}

func newAuthCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "auth",
		Short: "Manage stored credentials (login, status, logout)",
		Long: "Manage the logins stored in the credentials file (~/.config/meshy/credentials.v2.json,\n" +
			"credentials.v2.dev.json for a non-production MESHY_BASE_URL_V2). The 0.8 releases\n" +
			"read and write the same file, so a login made by either works for both.",
	}
	c.AddCommand(newAuthLoginCommand(), newAuthStatusCommand(), newAuthLogoutCommand())
	return c
}

// authStore is the credentials file of this invocation's API base.
func authStore(inv *Invocation) (*auth.Store, string, error) {
	r := inv.Auth()
	baseURL, err := r.BaseURL()
	if err != nil {
		return nil, "", err
	}
	store, err := r.Store(baseURL)
	return store, baseURL, err
}

type loginResult struct {
	Status          string `json:"status"`
	Profile         string `json:"profile"`
	ActiveProfile   string `json:"active_profile"`
	Credential      string `json:"credential"`
	CredentialsFile string `json:"credentials_file"`
}

func newAuthLoginCommand() *cobra.Command {
	var withKey, region string
	c := &cobra.Command{
		Use:   "login --with-key <key>",
		Short: "Store an API key as a profile (--profile, default \"default\") and make it active",
		Long: "Store an API key, sealed under the OS key store, as the profile --profile names\n" +
			"(default \"default\") and make it the active profile. --region cn stores the login\n" +
			"for the China site, and later commands default to it.",
		Args: cobra.NoArgs,
	}
	c.Flags().StringVar(&withKey, "with-key", "", "the API key to store (msy_...)")
	c.Flags().StringVar(&region, "region", "", "global or cn (China site); remembered for later commands (default: MESHY_REGION, else the stored one)")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		if !c.Flags().Changed("with-key") {
			return nil, nil, output.Errorf(output.CodeUsage, "signing in through the browser is not available in this build yet; pass --with-key msy_... or export %s", auth.APIKeyEnv)
		}
		key := strings.TrimSpace(withKey)
		if key == "" {
			return nil, nil, output.Errorf(output.CodeUsage, "--with-key requires a non-empty API key (msy_...)")
		}
		r := inv.Auth()
		var baseURL string
		if region != "" {
			parsed, err := auth.ParseRegion(region, "--region")
			if err != nil {
				return nil, nil, err
			}
			if baseURL, err = r.BaseURLIn(parsed); err != nil {
				return nil, nil, err
			}
		} else {
			// Like 0.x, the region a login is stored for defaults to the
			// active profile's, not to that of the profile being written.
			active := *r
			active.Profile = ""
			var err error
			if baseURL, err = active.BaseURL(); err != nil {
				return nil, nil, err
			}
		}
		store, err := r.Store(baseURL)
		if err != nil {
			return nil, nil, err
		}
		name := cmp.Or(inv.Globals.Profile, auth.DefaultProfile)
		f, err := store.SaveProfile(ctx, name, auth.Profile{Kind: auth.KindAPIKey, APIKey: key, Region: string(auth.RegionOf(baseURL))})
		if err != nil {
			return nil, nil, err
		}
		return loginResult{Status: "logged_in", Profile: name, ActiveProfile: f.ActiveProfile,
			Credential: auth.MaskSecret(key), CredentialsFile: store.Path}, nil, nil
	})
	return c
}

type statusResult struct {
	Authenticated   bool            `json:"authenticated"`
	Source          auth.Source     `json:"source"`
	Kind            auth.Kind       `json:"kind"`
	Profile         *string         `json:"profile"`
	Credential      string          `json:"credential"`
	Account         json.RawMessage `json:"account"`
	ExpiresAt       *int64          `json:"expires_at"`
	CredentialsFile string          `json:"credentials_file"`
	BaseURL         string          `json:"base_url"`
	Profiles        []string        `json:"profiles"`
	ActiveProfile   *string         `json:"active_profile"`
	// Token and Subject are set by --show-token; Subject is null when the
	// credential's account is not known.
	Token   string          `json:"token,omitempty"`
	Subject json.RawMessage `json:"subject,omitempty"`
}

// unauthenticatedResult is the result of a status that found no usable
// credential.
type unauthenticatedResult struct {
	Authenticated   bool     `json:"authenticated"`
	CredentialsFile string   `json:"credentials_file"`
	Profiles        []string `json:"profiles"`
	ActiveProfile   *string  `json:"active_profile"`
}

func newAuthStatusCommand() *cobra.Command {
	var showToken bool
	c := &cobra.Command{
		Use:   "status",
		Short: "Show which credential is in effect, where it came from and who it belongs to",
		Long: "Show which credential a command would send, where it came from (env, env-file,\n" +
			"host or file), the stored profile and account, and the profiles in the credentials\n" +
			"file. Without a usable credential it fails with code auth (exit 3) and still\n" +
			"reports the file and its profiles.",
		Args: cobra.NoArgs,
	}
	c.Flags().BoolVar(&showToken, "show-token", false, "also print the credential itself, for a host app that hands it to sandboxed tools")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		store, baseURL, err := authStore(inv)
		if err != nil {
			return nil, nil, err
		}
		// A corrupt file must not stop status from naming the file: that is
		// when the path matters most.
		f, _ := store.Read()
		var active *string
		if f != nil {
			active = &f.ActiveProfile
		}
		cred, err := inv.Auth().Resolve(ctx, baseURL)
		if err != nil {
			if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeAuth {
				failed := *e
				failed.Result = unauthenticatedResult{CredentialsFile: store.Path, Profiles: f.ProfileNames(), ActiveProfile: active}
				return nil, nil, &failed
			}
			return nil, nil, err
		}
		res := statusResult{Authenticated: true, Source: cred.Source, Kind: cred.Kind, Credential: auth.MaskSecret(cred.Token),
			CredentialsFile: store.Path, BaseURL: baseURL, Profiles: f.ProfileNames(), ActiveProfile: active}
		if cred.Source == auth.SourceFile {
			res.Profile = &cred.Profile
			if f != nil && f.Profiles[cred.Profile] != nil {
				res.Account = f.Profiles[cred.Profile].Account
			}
			if cred.Kind == auth.KindOAuth && cred.ExpiresAt != 0 {
				res.ExpiresAt = &cred.ExpiresAt
			}
		}
		if showToken {
			res.Token = cred.Token
			res.Subject = json.RawMessage("null")
			if subject := cmp.Or(cred.Subject, cred.LoginID); subject != "" {
				res.Subject, _ = json.Marshal(subject)
			}
		}
		return res, nil, nil
	})
	return c
}

type logoutResult struct {
	Status          string   `json:"status"`
	Profile         string   `json:"profile"`
	CredentialsFile string   `json:"credentials_file"`
	Profiles        []string `json:"profiles"`
	ActiveProfile   string   `json:"active_profile"`
}

type deleteResult struct {
	Status          string `json:"status"`
	CredentialsFile string `json:"credentials_file"`
}

func newAuthLogoutCommand() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "logout",
		Short: "Remove a stored profile (--profile, default the active one) from this machine",
		Long: "Remove the profile --profile names, or the active one, from the credentials file of\n" +
			"the current environment. --all deletes the whole file. The credential itself stays\n" +
			"valid: revoke an API key in the Meshy dashboard.",
		Args: cobra.NoArgs,
	}
	c.Flags().BoolVar(&all, "all", false, "delete the whole credentials file for this environment")
	c.RunE = RunE(func(ctx context.Context, inv *Invocation, _ []string) (any, []output.Warning, error) {
		store, _, err := authStore(inv)
		if err != nil {
			return nil, nil, err
		}
		if all {
			deleted, err := store.Delete(ctx)
			if err != nil {
				return nil, nil, err
			}
			status := "nothing_to_delete"
			if deleted {
				status = "deleted"
			}
			return deleteResult{Status: status, CredentialsFile: store.Path}, nil, nil
		}
		f, err := store.Read()
		if err != nil {
			return nil, nil, err
		}
		target := inv.Globals.Profile
		if target == "" && f != nil {
			target = f.ActiveProfile
		}
		target = cmp.Or(target, auth.DefaultProfile)
		removed, after, err := store.RemoveProfile(ctx, target)
		if err != nil {
			return nil, nil, err
		}
		status := "nothing_to_remove"
		if removed {
			status = "removed"
		}
		return logoutResult{Status: status, Profile: target,
			CredentialsFile: store.Path, Profiles: after.ProfileNames(), ActiveProfile: after.ActiveProfile}, nil, nil
	})
	return c
}
