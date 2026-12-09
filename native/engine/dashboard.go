package engine

import (
	"net"
	"net/http"
	"strconv"
)

// Dashboard serves the local Kubernetes identity only to requests for the bound loopback host.
func Dashboard(host string, port int, next http.Handler) http.Handler {
	local := net.JoinHostPort(host, strconv.Itoa(port))
	localhost := net.JoinHostPort("localhost", strconv.Itoa(port))
	return http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != local && r.Host != localhost {
			http.Error(w, "invalid dashboard host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}
