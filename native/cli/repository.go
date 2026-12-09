package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

const repoService = "/repository.RepositoryService/"
const credsService = "/repocreds.RepoCredsService/"

func nativeRepositories(credentials bool) []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List repositories", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get REPO", Short: "Get a configured repository", Args: cobra.ExactArgs(1)}
	del := &cobra.Command{Use: "rm URL...", Short: "Remove repositories", Args: cobra.MinimumNArgs(1)}
	add := &cobra.Command{Use: "add URL", Short: "Configure repository access", Args: cobra.ExactArgs(1)}
	for _, cmd := range []*cobra.Command{list, get} {
		cmd.Flags().StringP("output", "o", "wide", "Output format (wide, url, json or yaml)")
	}
	if !credentials {
		for _, cmd := range []*cobra.Command{list, get} {
			cmd.Flags().String("refresh", "", "Use hard to refresh connection status")
		}
		get.Flags().String("project", "", "Repository project")
		del.Flags().String("project", "", "Repository project")
	}
	fields := repoAddFields(credentials)
	addRepoOptions(add, fields)
	add.Flags().Bool("upsert", false, "Update an existing entry")
	actions := []nativeAction{{list, readRepos}, {del, removeNativeRepos}, {add, func(c *cobra.Command, args []string, p *profileAPI) error {
		return addNativeRepo(c, p, args[0], fields, credentials)
	}}}
	if !credentials {
		actions = append(actions, nativeAction{get, readRepos})
	}
	return actions
}

func addRepoOptions(add *cobra.Command, fields []repoOption) {
	for _, opt := range fields {
		switch opt.kind {
		case "bool":
			add.Flags().Bool(opt.name, false, opt.description)
		case "int":
			add.Flags().Int64(opt.name, 0, opt.description)
		default:
			initial := ""
			if opt.name == "type" {
				initial = "git"
			}
			add.Flags().String(opt.name, initial, opt.description)
		}
	}
}

type repoOption struct{ name, field, kind, description string }

func repoAddFields(creds bool) []repoOption {
	opts := []repoOption{
		{"type", "type", "", "Repository type (git, helm or oci)"},
		{"username", "username", "", "Repository user"}, {"password", "password", "", "Repository password"}, {"bearer-token", "bearerToken", "", "Repository bearer token"},
		{"ssh-private-key-path", "sshPrivateKey", "file", "SSH private key file"}, {"tls-client-cert-path", "tlsClientCertData", "file", "Client TLS certificate file"}, {"tls-client-cert-key-path", "tlsClientCertKey", "file", "Client TLS key file"},
		{"github-app-id", "githubAppID", "int", "GitHub App ID"}, {"github-app-installation-id", "githubAppInstallationID", "int", "GitHub App installation ID"}, {"github-app-enterprise-base-url", "githubAppEnterpriseBaseUrl", "", "GitHub Enterprise API URL"}, {"github-app-private-key-path", "githubAppPrivateKey", "file", "GitHub App private key file"},
		{"gcp-service-account-key-path", "gcpServiceAccountKey", "file", "Google Cloud service account key file"},
		{"enable-oci", "enableOCI", "bool", "Enable Helm OCI support"}, {"insecure-oci-force-http", "insecureOCIForceHttp", "bool", "Use HTTP for OCI requests"}, {"force-http-basic-auth", "forceHttpBasicAuth", "bool", "Force HTTP basic authentication"},
		{"use-azure-workload-identity", "useAzureWorkloadIdentity", "bool", "Use Azure workload identity"},
		{"azure-service-principal-tenant-id", "azureServicePrincipalTenantId", "", "Azure tenant ID"}, {"azure-service-principal-client-id", "azureServicePrincipalClientId", "", "Azure client ID"}, {"azure-service-principal-client-secret", "azureServicePrincipalClientSecret", "", "Azure client secret"}, {"azure-active-directory-endpoint", "azureActiveDirectoryEndpoint", "", "Azure Active Directory endpoint"},
	}
	if creds {
		return append(opts, repoOption{"proxy-url", "proxy", "", "Repository proxy URL"})
	}
	return append(opts, []repoOption{
		{"name", "name", "", "Repository name"}, {"project", "project", "", "Repository project"}, {"enable-lfs", "enableLfs", "bool", "Enable Git LFS"},
		{"proxy", "proxy", "", "Repository proxy URL"}, {"no-proxy", "noProxy", "", "Proxy exclusions"},
		{"insecure-ignore-host-key", "insecureIgnoreHostKey", "bool", "Skip SSH host key verification"}, {"insecure-skip-server-verification", "insecure", "bool", "Skip server verification"},
		{"depth", "depth", "int", "Git clone depth"}, {"webhook-manifest-cache-warm-disabled", "webhookManifestCacheWarmDisabled", "bool", "Disable manifest cache warming"},
	}...)
}

func repoOptions(c *cobra.Command, address string, fields []repoOption, creds bool) (map[string]any, error) {
	f := c.Flags()
	repo := map[string]any{}
	str := func(k string) string { v, _ := f.GetString(k); return v }
	secure := strings.HasPrefix(strings.ToLower(address), "https://")
	if (str("tls-client-cert-path") == "") != (str("tls-client-cert-key-path") == "") {
		return nil, errors.New("--tls-client-cert-path and --tls-client-cert-key-path must be specified together")
	}
	for _, opt := range fields {
		if !f.Changed(opt.name) && opt.name != "type" {
			continue
		}
		switch opt.kind {
		case "bool":
			repo[opt.field], _ = f.GetBool(opt.name)
		case "int":
			repo[opt.field], _ = f.GetInt64(opt.name)
		case "file":
			if str(opt.name) == "" {
				continue
			}
			if opt.field == "sshPrivateKey" {
				if !projectSSHURL.MatchString(address) {
					return nil, fmt.Errorf("--%s requires an SSH repository", opt.name)
				}
			} else if !secure {
				return nil, fmt.Errorf("--%s requires an HTTPS repository", opt.name)
			}
			b, err := os.ReadFile(str(opt.name))
			if err != nil {
				return nil, err
			}
			repo[opt.field] = string(b)
		default:
			repo[opt.field] = str(opt.name)
		}
	}
	if !creds && repo["type"] == "helm" && str("name") == "" {
		return nil, errors.New("specify --name for repositories of type helm")
	}
	if repo["insecureOCIForceHttp"] == true && !(repo["type"] == "oci" || repo["type"] == "helm" && repo["enableOCI"] == true) {
		return nil, errors.New("--insecure-oci-force-http requires --type oci or Helm with --enable-oci")
	}
	if str("bearer-token") != "" && (!secure || str("type") != "git" || str("password") != "") {
		return nil, errors.New("--bearer-token requires an HTTPS Git repository and cannot be combined with --password")
	}
	if str("username") != "" && str("password") == "" && str("bearer-token") == "" {
		in, ok := c.InOrStdin().(*os.File)
		if !ok || !term.IsTerminal(int(in.Fd())) {
			return nil, errors.New("repository authentication requires --password or an interactive terminal")
		}
		fmt.Fprint(c.ErrOrStderr(), "Repository password: ")
		pass, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(c.ErrOrStderr())
		if err != nil {
			return nil, err
		}
		repo["password"] = string(pass)
	}
	return repo, nil
}

func addNativeRepo(c *cobra.Command, p *profileAPI, address string, fields []repoOption, creds bool) error {
	repo, err := repoOptions(c, address, fields, creds)
	if err != nil {
		return err
	}
	f := c.Flags()
	upsert, _ := f.GetBool("upsert")
	if creds {
		repo["url"] = address
		var created struct{ URL string }
		if err := p.client.Invoke(c.Context(), credsService+"CreateRepositoryCredentials", p.token, map[string]any{"upsert": upsert, "creds": repo}, &created); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Repository credentials for '%s' added\n", created.URL)
		return nil
	}
	repo["repo"] = address
	// CreateRepository tests unscoped repository access before saving it. Scoped repositories require a separate check.
	if project, _ := repo["project"].(string); project != "" {
		check := map[string]any{}
		for k, v := range repo {
			switch k {
			case "enableLfs", "depth", "noProxy", "insecureIgnoreHostKey", "webhookManifestCacheWarmDisabled":
				continue
			case "enableOCI":
				k = "enableOci"
			case "insecureOCIForceHttp":
				k = "insecureOciForceHttp"
			}
			check[k] = v
		}
		check["insecure"] = repo["insecure"] == true || repo["insecureIgnoreHostKey"] == true || repo["insecureOCIForceHttp"] == true
		if err := p.client.Invoke(c.Context(), repoService+"ValidateAccess", p.token, check, nil); err != nil {
			return err
		}
	}
	var created struct{ Repo string }
	if err := p.client.Invoke(c.Context(), repoService+"CreateRepository", p.token, map[string]any{"repo": repo, "upsert": upsert}, &created); err != nil {
		return err
	}
	fmt.Fprintf(c.OutOrStdout(), "Repository '%s' added\n", created.Repo)
	return nil
}

type nativeRepoRow struct {
	URL, Repo, Name, Project, Type, Username, Password, BearerToken, SSHPrivateKey, TLSClientCertData, GithubAppPrivateKey, AzureServicePrincipalClientSecret string
	InheritedCreds, EnableLFS, EnableOCI, InsecureIgnoreHostKey, Insecure, InsecureOCIForceHTTP, UseAzureWorkloadIdentity                                     bool
	ConnectionState                                                                                                                                           struct{ Status, Message string }
}

func readRepos(c *cobra.Command, args []string, p *profileAPI) error {
	creds := c.Parent().Name() == "repocreds"
	format, _ := c.Flags().GetString("output")
	refresh, _ := c.Flags().GetString("refresh")
	if refresh != "" && refresh != "hard" {
		return errors.New("--refresh must be hard")
	}
	q := map[string]any{"forceRefresh": refresh == "hard"}
	var items []json.RawMessage
	if len(args) > 0 {
		q["repo"] = args[0]
		q["appProject"], _ = c.Flags().GetString("project")
		var raw json.RawMessage
		if err := p.client.Invoke(c.Context(), repoService+"Get", p.token, q, &raw); err != nil {
			return err
		}
		if format == "json" || format == "yaml" {
			return writeNativeObject(c, raw, format)
		}
		items = []json.RawMessage{raw}
	} else {
		method := repoService + "ListRepositories"
		if creds {
			method = credsService + "ListRepositoryCredentials"
			q = nil
		}
		var list struct{ Items []json.RawMessage }
		if err := p.client.Invoke(c.Context(), method, p.token, q, &list); err != nil {
			return err
		}
		items = list.Items
		if items == nil {
			items = []json.RawMessage{}
		}
		if format == "json" || format == "yaml" {
			return writeNativeObject(c, items, format)
		}
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	switch format {
	case "url":
	case "", "wide":
		if creds {
			fmt.Fprintln(w, "URL PATTERN\tUSERNAME\tSSH_CREDS\tTLS_CREDS")
		} else {
			fmt.Fprintln(w, "TYPE\tNAME\tREPO\tINSECURE\tOCI\tLFS\tCREDS\tSTATUS\tMESSAGE\tPROJECT")
		}
	default:
		return fmt.Errorf("unknown output format: %s", format)
	}
	for _, raw := range items {
		var r nativeRepoRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		if format == "url" {
			address := r.Repo
			if creds {
				address = r.URL
			}
			fmt.Fprintln(w, address)
			continue
		}
		if creds {
			if r.Username == "" {
				r.Username = "-"
			}
			fmt.Fprintf(w, "%s\t%s\t%v\t%v\n", r.URL, r.Username, r.SSHPrivateKey != "", r.TLSClientCertData != "")
		} else {
			hasCreds := strconv.FormatBool(r.Username != "" || r.Password != "" || r.BearerToken != "" || r.SSHPrivateKey != "" || r.TLSClientCertData != "" || r.GithubAppPrivateKey != "" || r.UseAzureWorkloadIdentity || r.AzureServicePrincipalClientSecret != "")
			if r.InheritedCreds {
				hasCreds = "inherited"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%v\t%v\t%s\t%s\t%s\t%s\n", r.Type, r.Name, r.Repo, r.Insecure || r.InsecureIgnoreHostKey || r.InsecureOCIForceHTTP, r.EnableOCI, r.EnableLFS, hasCreds, r.ConnectionState.Status, r.ConnectionState.Message, r.Project)
		}
	}
	return w.Flush()
}
func removeNativeRepos(c *cobra.Command, args []string, p *profileAPI) error {
	for _, address := range args {
		confirmed, err := confirmAction(c, fmt.Sprintf("Are you sure you want to remove '%s'? [y/n] ", address))
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Fprintf(c.OutOrStdout(), "The command to remove '%s' was cancelled.\n", address)
			continue
		}
		method, description := repoService+"DeleteRepository", "Repository"
		q := map[string]string{"repo": address}
		q["appProject"], _ = c.Flags().GetString("project")
		if c.Parent().Name() == "repocreds" {
			method = credsService + "DeleteRepositoryCredentials"
			description = "Repository credentials for"
			q = map[string]string{"url": address}
		}
		if err := p.client.Invoke(c.Context(), method, p.token, q, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "%s '%s' removed\n", description, address)
	}
	return nil
}
