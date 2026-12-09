package commands

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"

	"github.com/cognelis/argocd-cli/native/engine"
	"github.com/spf13/cobra"
)

// The connected build serves the deployed UI. Its original Argo CD authentication stays in effect.
func forwardDashboard(ctx context.Context, c *cobra.Command, o engine.Options) error {
	host := o.Host
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("dashboard address must be loopback")
	}
	port, stop, err := o.Forward(ctx, 8080, "app.kubernetes.io/name="+componentName(c, "server-name", "argocd-server"))
	if err != nil {
		return err
	}
	defer stop()
	upstream := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	// The authenticated Kubernetes port-forward has already selected this pod.
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
	defer tr.CloseIdleConnections()
	scheme := "http"
	plain, _ := c.Flags().GetBool("plaintext")
	if !plain {
		dial := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: tr.TLSClientConfig}
		if conn, e := dial.DialContext(ctx, "tcp", upstream); e == nil {
			conn.Close()
			scheme = "https"
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	target := &url.URL{Scheme: scheme, Host: upstream}
	proxy := &httputil.ReverseProxy{Transport: tr, Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target); r.SetXForwarded() }}
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(o.Port)))
	if err != nil {
		return err
	}
	defer l.Close()
	addr := l.Addr().String()
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: engine.Dashboard(host, l.Addr().(*net.TCPAddr).Port, proxy)}
	closeOnCancel := context.AfterFunc(ctx, func() { srv.Close() })
	defer closeOnCancel()
	fmt.Fprintf(c.OutOrStdout(), "Argo CD UI is available at http://%s\n", addr)
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
