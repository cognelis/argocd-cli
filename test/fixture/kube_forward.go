// Package testkube supplies a loopback kubelet port-forward endpoint for integration tests.
package testkube

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
)

func Forward(w http.ResponseWriter, r *http.Request, addr string, port int) {
	if r.Method != http.MethodPost {
		http.Error(w, "SPDY only", http.StatusBadRequest)
		return
	}
	if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
		return
	}
	conn := spdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, ready <-chan struct{}) error {
		if stream.Headers().Get("port") != strconv.Itoa(port) {
			return fmt.Errorf("unexpected pod port")
		}
		if stream.Headers().Get("streamType") == "data" {
			go func() {
				<-ready
				defer stream.Close()
				target, err := net.DialTimeout("tcp", addr, time.Second)
				if err != nil {
					return
				}
				defer target.Close()
				go func() { io.Copy(target, stream); target.(*net.TCPConn).CloseWrite() }()
				io.Copy(stream, target)
			}()
		}
		return nil
	})
	if conn != nil {
		<-conn.CloseChan()
	}
}
