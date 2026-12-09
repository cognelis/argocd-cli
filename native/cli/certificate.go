package commands

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

const certificateService = "/certificate.CertificateService/"

type repoCert struct {
	ServerName  string `json:"serverName"`
	CertType    string `json:"certType"`
	CertSubType string `json:"certSubType,omitempty"`
	CertData    []byte `json:"certData,omitempty"`
	CertInfo    string `json:"certInfo,omitempty"`
}

func nativeCertificates() []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List trusted repository certificates", Args: cobra.NoArgs}
	del := &cobra.Command{Use: "rm REPOSERVER", Short: "Remove trusted repository certificates", Args: cobra.ExactArgs(1)}
	for _, c := range []*cobra.Command{list, del} {
		c.Flags().String("cert-type", "", "Certificate type (https or ssh)")
	}
	del.Flags().String("cert-sub-type", "", "SSH key type")
	list.Flags().StringP("output", "o", "wide", "Output format (wide, json or yaml)")
	list.Flags().String("sort", "", "Sort by hostname or type")
	list.Flags().String("hostname-pattern", "", "Hostname glob pattern")
	tls := &cobra.Command{Use: "add-tls REPOSERVER", Short: "Trust TLS certificates for a repository host", Args: cobra.ExactArgs(1)}
	known := &cobra.Command{Use: "add-ssh", Short: "Trust SSH host keys from known_hosts data", Args: cobra.NoArgs}
	for _, c := range []*cobra.Command{tls, known} {
		c.Flags().String("from", "", "Input file (defaults to stdin)")
		c.Flags().Bool("upsert", false, "Replace existing entries")
	}
	known.Flags().Bool("batch", false, "Read SSH known hosts entries")
	return []nativeAction{{list, queryRepoCerts}, {del, queryRepoCerts}, {tls, addRepoCerts}, {known, addRepoCerts}}
}
func queryRepoCerts(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	kind, _ := f.GetString("cert-type")
	q := map[string]string{"certType": kind}
	del := c.Name() == "rm"
	method := "ListCertificates"
	if del {
		if args[0] == "*" {
			return errors.New("a single wildcard is not allowed as the repository hostname")
		}
		yes, err := confirmAction(c, fmt.Sprintf("Are you sure you want to remove all certificates for '%s'? [y/n] ", args[0]))
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintf(c.OutOrStdout(), "The command to remove all certificates for '%s' was cancelled.\n", args[0])
			return nil
		}
		method = "DeleteCertificate"
		q["hostNamePattern"] = args[0]
		q["certSubType"], _ = f.GetString("cert-sub-type")
	} else {
		if kind != "" && kind != "https" && kind != "ssh" {
			return errors.New("--cert-type must be either ssh or https")
		}
		q["hostNamePattern"], _ = f.GetString("hostname-pattern")
	}
	var data struct{ Items []json.RawMessage }
	if err := p.client.Invoke(c.Context(), certificateService+method, p.token, q, &data); err != nil {
		return err
	}
	format, _ := f.GetString("output")
	if format == "json" || format == "yaml" {
		if data.Items == nil {
			data.Items = []json.RawMessage{}
		}
		return writeNativeObject(c, data.Items, format)
	}
	if format != "" && format != "wide" {
		return fmt.Errorf("unknown output format: %s", format)
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	var items []repoCert
	for _, b := range data.Items {
		var r repoCert
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		items = append(items, r)
	}
	if del {
		if len(items) == 0 {
			fmt.Fprintln(w, "No certificates were removed (none matched the given pattern)")
		}
		for _, r := range items {
			fmt.Fprintf(w, "Removed cert for '%s' of type '%s' (subtype '%s')\n", r.ServerName, r.CertType, r.CertSubType)
		}
	} else {
		order, _ := f.GetString("sort")
		slices.SortStableFunc(items, func(a, b repoCert) int {
			switch order {
			case "type":
				return strings.Compare(a.CertType, b.CertType)
			case "", "hostname":
				return strings.Compare(a.ServerName, b.ServerName)
			default:
				return 0
			}
		})
		fmt.Fprintln(w, "HOSTNAME\tTYPE\tSUBTYPE\tINFO")
		for _, r := range items {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ServerName, r.CertType, r.CertSubType, r.CertInfo)
		}
	}
	return w.Flush()
}
func addRepoCerts(c *cobra.Command, args []string, p *profileAPI) error {
	path, _ := c.Flags().GetString("from")
	var in io.Reader = c.InOrStdin()
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	scanner := bufio.NewScanner(in)
	sshInput := c.Name() == "add-ssh"
	var items []repoCert
	var bundle []string
	var err error
	if sshInput {
		if batch, _ := c.Flags().GetBool("batch"); !batch {
			return errors.New("specify --batch to read SSH known hosts data")
		}
		items, err = readKnownHostCerts(scanner)
		if err == nil && len(items) == 0 {
			return errors.New("no valid SSH known hosts data found")
		}
	} else {
		bundle, err = readTrustedPEM(scanner, c.ErrOrStderr())
		if err == nil && len(bundle) == 0 {
			fmt.Fprintln(c.OutOrStdout(), "No valid certificates have been detected in the stream.")
			return nil
		}
		items = []repoCert{{ServerName: args[0], CertType: "https", CertData: []byte(strings.Join(bundle, "\n"))}}
	}
	if err != nil {
		return err
	}
	upsert, _ := c.Flags().GetBool("upsert")
	var created struct{ Items []repoCert }
	if err := p.client.Invoke(c.Context(), certificateService+"CreateCertificate", p.token, map[string]any{"certificates": map[string]any{"items": items}, "upsert": upsert}, &created); err != nil {
		return err
	}
	if sshInput {
		fmt.Fprintf(c.OutOrStdout(), "Successfully created %d SSH known host entries\n", len(created.Items))
	} else {
		fmt.Fprintf(c.OutOrStdout(), "Created/updated TLS certificate entry for repository server %s with %d unique PEM certificates\n", args[0], len(bundle))
	}
	return nil
}
func readTrustedPEM(s *bufio.Scanner, w io.Writer) ([]string, error) {
	var bundle []string
	seen := map[[32]byte]bool{}
	var cert bytes.Buffer
	lines, total := 0, 0
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if lines == 0 && line != "-----BEGIN CERTIFICATE-----" {
			continue
		}
		cert.WriteString(line + "\n")
		lines++
		if lines > 128 {
			return nil, errors.New("maximum number of certificate lines exceeded")
		}
		if line != "-----END CERTIFICATE-----" {
			continue
		}
		total++
		if total > 256 {
			return nil, errors.New("certificate count limit exceeded")
		}
		block, _ := pem.Decode(cert.Bytes())
		if block == nil {
			return nil, errors.New("invalid PEM certificate")
		}
		x, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		key := sha256.Sum256(x.Raw)
		if seen[key] {
			fmt.Fprintf(w, "Duplicate certificate %x skipped.\n", key)
		} else {
			seen[key] = true
			bundle = append(bundle, cert.String())
		}
		lines = 0
		cert.Reset()
	}
	if lines != 0 {
		return nil, errors.New("incomplete PEM certificate")
	}
	return bundle, s.Err()
}
func readKnownHostCerts(s *bufio.Scanner) ([]repoCert, error) {
	var certs []repoCert
	total := 0
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		marker, hosts, key, _, _, err := ssh.ParseKnownHosts([]byte(line))
		if err != nil {
			return nil, errors.New("invalid SSH known hosts entry")
		}
		if marker != "" {
			return nil, errors.New("marked known hosts entries cannot be imported as trusted host keys")
		}
		total++
		if total > 256 {
			return nil, errors.New("SSH known hosts entry limit exceeded")
		}
		data := []byte(base64.StdEncoding.EncodeToString(key.Marshal()))
		for _, host := range hosts {
			certs = append(certs, repoCert{ServerName: host, CertType: "ssh", CertSubType: key.Type(), CertData: data})
		}
	}
	return certs, s.Err()
}
