package commands

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	giturls "github.com/chainguard-dev/git-urls"
	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func addNotificationRepoFlags(c *cobra.Command) {
	f := c.PersistentFlags()
	f.String("argocd-repo-server", "argocd-repo-server:8081", "Repository server address")
	f.Bool("argocd-repo-server-plaintext", false, "Disable TLS to the repository server")
	f.Bool("argocd-repo-server-strict-tls", false, "Verify the repository server certificate")
	f.MarkDeprecated("argocd-repo-server-strict-tls", "use --repo-server-ca-cert-path")
	for _, v := range []struct{ name, env, fallback string }{
		{"repo-server-ca-cert-path", "ARGOCD_REPO_SERVER_CA_CERT_PATH", ""},
		{"repo-server-client-cert-path", "ARGOCD_REPO_SERVER_CLIENT_CERT_PATH", "/app/config/reposerver/mtls/client.crt"},
		{"repo-server-client-cert-key-path", "ARGOCD_REPO_SERVER_CLIENT_CERT_KEY_PATH", "/app/config/reposerver/mtls/client.key"},
	} {
		value := os.Getenv(v.env)
		if value == "" {
			value = v.fallback
		}
		f.String(v.name, value, "Repository server TLS certificate or key path")
	}
}

func (s notificationSource) repoClient() (*api.Client, error) {
	f := s.cmd.Flags()
	host, _ := f.GetString("argocd-repo-server")
	plain, _ := f.GetBool("argocd-repo-server-plaintext")
	ca, _ := f.GetString("repo-server-ca-cert-path")
	strict, _ := f.GetBool("argocd-repo-server-strict-tls")
	cert, _ := f.GetString("repo-server-client-cert-path")
	key, _ := f.GetString("repo-server-client-cert-key-path")
	endpoint := api.Server{Address: host, Plaintext: plain, Insecure: ca == "" && !strict}
	if !plain {
		if strict && ca == "" {
			dir := os.Getenv("ARGOCD_APP_CONF_PATH")
			if dir == "" {
				dir = "/app/config"
			}
			for _, name := range []string{"tls.crt", "ca.crt"} {
				path := filepath.Join(dir, "reposerver", "tls", name)
				if _, err := os.Stat(path); err == nil {
					ca = path
					break
				}
			}
		}
		if !f.Changed("repo-server-client-cert-path") && !f.Changed("repo-server-client-cert-key-path") && os.Getenv("ARGOCD_REPO_SERVER_CLIENT_CERT_PATH") == "" && os.Getenv("ARGOCD_REPO_SERVER_CLIENT_CERT_KEY_PATH") == "" {
			_, a := os.Stat(cert)
			_, b := os.Stat(key)
			if errors.Is(a, os.ErrNotExist) && errors.Is(b, os.ErrNotExist) {
				cert, key = "", ""
			}
		}
		if (cert == "") != (key == "") {
			return nil, errors.New("repository mTLS requires a certificate and private key")
		}
		for _, pair := range []struct {
			path  string
			value *string
		}{{ca, &endpoint.CA}, {cert, &endpoint.ClientCert}, {key, &endpoint.ClientKey}} {
			if pair.path == "" {
				continue
			}
			data, err := os.ReadFile(pair.path)
			if err != nil {
				return nil, err
			}
			*pair.value = base64.StdEncoding.EncodeToString(data)
		}
	}
	client, err := api.New(endpoint)
	if err == nil {
		client.UseRPC(false)
	}
	return client, err
}

type notifyHelmParameter struct {
	Name, Value, Path string
	ForceString       bool
}
type notifyHelmDetails struct {
	Name, Values                                       string
	ValueFiles                                         []string
	Parameters, FileParameters, HelmParameterOverrides []notifyHelmParameter
}

func (h notifyHelmDetails) GetParameterValueByName(name string) string {
	for _, params := range [][]notifyHelmParameter{h.HelmParameterOverrides, h.Parameters} {
		for _, p := range params {
			if p.Name == name {
				return p.Value
			}
		}
	}
	return ""
}
func (h notifyHelmDetails) GetFileParameterPathByName(name string) string {
	for _, p := range h.FileParameters {
		if p.Name == name {
			return p.Path
		}
	}
	return ""
}

type notifyDetails struct {
	Type      string
	Helm      *notifyHelmDetails
	Kustomize *struct{ Images []string }
	Directory *struct{}
}
type notifyCommit struct {
	Author, Message string
	Date            time.Time
	Tags            []string
}

func (s notificationSource) repoExpressions(app map[string]any) map[string]any {
	return map[string]any{
		"RepoURLToHTTPS": func(raw string) string {
			u, err := giturls.Parse(raw)
			if err != nil {
				panic("invalid repository URL")
			}
			u.Scheme = "https"
			u.User = nil
			return u.String()
		},
		"FullNameByRepoURL": func(raw string) string {
			u, err := giturls.Parse(raw)
			if err != nil {
				panic("invalid repository URL")
			}
			p := strings.TrimSuffix(u.Path, ".git")
			parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
			if len(parts) >= 2 {
				return strings.Join(parts[:2], "/")
			}
			return p
		},
		"QueryEscape": url.QueryEscape,
		"GetCommitMetadata": func(sha string) any {
			v, err := s.repoRequest(app, false, sha)
			if err != nil {
				panic(err)
			}
			return v
		},
		"GetAppDetails": func() any {
			v, err := s.repoRequest(app, true, "")
			if err != nil {
				panic(err)
			}
			return v
		},
	}
}

func (s notificationSource) repoRequest(app map[string]any, details bool, sha string) (any, error) {
	src, _, _ := unstructured.NestedMap(app, "spec", "source")
	if src == nil {
		sources, _, _ := unstructured.NestedSlice(app, "spec", "sources")
		if len(sources) > 0 {
			src, _ = sources[0].(map[string]any)
		}
	}
	repoURL, _ := src["repoURL"].(string)
	if repoURL == "" {
		return nil, errors.New("missing application repository URL")
	}
	project, _, _ := unstructured.NestedString(app, "spec", "project")
	k, err := s.kube()
	if err != nil {
		return nil, err
	}
	repos, creds, err := s.repoSettings(k, project)
	if err != nil {
		return nil, err
	}
	repo := resolvedNotifyRepo(repoURL, project, repos, creds)
	client, err := s.repoClient()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	ctx := s.cmd.Context()
	if !details {
		var metadata notifyCommit
		err = client.Invoke(ctx, "/repository.RepoServerService/GetRevisionMetadata", "", map[string]any{"repo": repo, "revision": sha}, &metadata)
		return metadata, err
	}
	cm, err := k.namespaced(kubeConfigMaps).Get(ctx, "argocd-cm", meta.GetOptions{})
	if err != nil {
		return nil, err
	}
	config, _, err := unstructured.NestedStringMap(cm.Object, "data")
	if err != nil {
		return nil, err
	}
	versions := map[string]map[string]string{}
	for key, path := range config {
		for _, prefix := range []string{"kustomize.version.", "kustomize.path."} {
			version, ok := strings.CutPrefix(key, prefix)
			if !ok {
				continue
			}
			if versions[version] != nil {
				return nil, fmt.Errorf("duplicate kustomize version %q", version)
			}
			versions[version] = map[string]string{"name": version, "path": path, "buildOptions": config["kustomize.buildOptions."+version]}
		}
	}
	var ver []map[string]string
	for _, key := range slices.Sorted(maps.Keys(versions)) {
		ver = append(ver, versions[key])
	}
	var helmRepos []map[string]any
	for _, r := range repos {
		if r["type"] == "helm" {
			address, _ := r["repo"].(string)
			helmRepos = append(helmRepos, resolvedNotifyRepo(address, project, repos, creds))
		}
	}
	schemes := strings.FieldsFunc(config["helm.valuesFileSchemes"], func(r rune) bool { return r == ',' || r == ' ' })
	name, _, _ := unstructured.NestedString(app, "metadata", "name")
	q := map[string]any{"appName": name, "source": src, "repo": repo, "repos": helmRepos, "kustomizeOptions": map[string]any{"buildOptions": config["kustomize.buildOptions"], "versions": ver}, "helmOptions": map[string]any{"valuesFileSchemes": schemes}}
	var result notifyDetails
	if err = client.Invoke(ctx, "/repository.RepoServerService/GetAppDetails", "", q, &result); err != nil {
		return nil, err
	}
	if result.Helm != nil {
		params, _, _ := unstructured.NestedSlice(src, "helm", "parameters")
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &result.Helm.HelmParameterOverrides); err != nil {
			return nil, err
		}
	}
	return result, nil
}

const notifyStringFields = "username password bearerToken sshPrivateKey tlsClientCertData tlsClientCertKey githubAppPrivateKey githubAppEnterpriseBaseUrl gcpServiceAccountKey proxy noProxy azureServicePrincipalClientId azureServicePrincipalClientSecret azureServicePrincipalTenantId azureActiveDirectoryEndpoint"
const notifyBooleanFields = "insecure insecureIgnoreHostKey enableLfs enableOCI insecureOCIForceHttp forceHttpBasicAuth useAzureWorkloadIdentity webhookManifestCacheWarmDisabled"

func (s notificationSource) repoSettings(k adminKube, project string) (repos, creds []map[string]any, err error) {
	for _, kind := range []string{"repository", "repo-creds"} {
		items, e := listKubeResources(s.cmd.Context(), k.namespaced(kubeSecrets), "argocd.argoproj.io/secret-type="+kind)
		if e != nil {
			return nil, nil, e
		}
		for _, secret := range items {
			data, _, e := unstructured.NestedStringMap(secret.Object, "data")
			if e != nil {
				return nil, nil, e
			}
			row := map[string]any{}
			for _, key := range strings.Fields("name project url " + notifyStringFields + " " + notifyBooleanFields + " githubAppID githubAppInstallationID depth") {
				if data[key] == "" {
					continue
				}
				decoded, e := base64.StdEncoding.DecodeString(data[key])
				if e != nil {
					return nil, nil, errors.New("invalid repository Secret encoding")
				}
				v := string(decoded)
				switch {
				case key == "url":
					row["repo"] = v
				case slices.Contains(strings.Fields(notifyBooleanFields), key):
					b, e := strconv.ParseBool(v)
					if e != nil {
						return nil, nil, fmt.Errorf("invalid %s boolean in repository Secret", key)
					}
					row[key] = b
				case key == "githubAppID" || key == "githubAppInstallationID" || key == "depth":
					n, e := strconv.ParseInt(v, 10, 64)
					if e != nil {
						return nil, nil, fmt.Errorf("invalid %s in repository Secret", key)
					}
					row[key] = n
				default:
					row[key] = v
				}
			}
			if row["project"] != nil && row["project"] != "" && row["project"] != project {
				continue
			}
			if encoded := data["type"]; encoded != "" {
				t, e := base64.StdEncoding.DecodeString(encoded)
				if e != nil {
					return nil, nil, errors.New("invalid repository type")
				}
				row["type"] = string(t)
			}
			if kind == "repository" {
				repos = append(repos, row)
			} else {
				creds = append(creds, row)
			}
		}
	}
	return repos, creds, nil
}

func notifyRepoURL(raw string) string {
	u, err := giturls.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimSuffix(raw, ".git")
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	return u.String()
}

func resolvedNotifyRepo(raw, project string, repos, creds []map[string]any) map[string]any {
	want := notifyRepoURL(raw)
	out := map[string]any{"repo": raw}
	for _, r := range repos {
		uri, _ := r["repo"].(string)
		if notifyRepoURL(uri) != want {
			continue
		}
		out = maps.Clone(r)
		if r["project"] == project {
			break
		}
	}
	for _, key := range strings.Fields("username password bearerToken sshPrivateKey tlsClientCertData githubAppPrivateKey useAzureWorkloadIdentity azureServicePrincipalClientSecret") {
		if v := out[key]; v != nil && v != false && v != "" {
			return out
		}
	}
	var best map[string]any
	length := 0
	for _, r := range creds {
		rawPrefix, _ := r["repo"].(string)
		prefix := notifyRepoURL(rawPrefix)
		if prefix != "" && len(prefix) > length && (want == prefix || strings.HasPrefix(want, prefix+"/")) {
			best = r
			length = len(prefix)
		}
	}
	for k, v := range best {
		switch k {
		case "repo", "name", "project":
			continue
		}
		if out[k] == nil {
			out[k] = v
		}
	}
	return out
}
