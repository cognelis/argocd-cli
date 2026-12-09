package grpcclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cognelis/argocd-cli/native/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRESTStreams(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/stream/applications", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") == "wait" {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprintln(w, `{"result":{"name":"one"}}`)
		fmt.Fprintln(w, `{"error":{"grpc_code":7,"message":"internal details"}}`)
	})
	mux.HandleFunc("POST /api/v1/applications/manifestsWithFiles", func(w http.ResponseWriter, r *http.Request) {
		in := bufio.NewScanner(r.Body)
		n := 0
		for in.Scan() {
			var item map[string]int
			if json.Unmarshal(in.Bytes(), &item) != nil || item["index"] != n {
				t.Error("invalid upload record")
			}
			n++
		}
		fmt.Fprintf(w, `{"count":%d}`, n)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	client, err := api.New(api.Server{Address: host, Plaintext: true})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, closer, err := Open(Options{Address: host, Plaintext: true, Gateway: client, MaxMessage: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	watch := func(name string) grpc.ClientStream {
		t.Helper()
		w, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, "/application.ApplicationService/Watch")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.SendMsg(map[string]string{"name": name}); err != nil {
			t.Fatal(err)
		}
		if err := w.CloseSend(); err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := watch("one")
	var event map[string]string
	if err := w.RecvMsg(&event); err != nil || event["name"] != "one" {
		t.Fatal("watch", err)
	}
	if err := w.RecvMsg(&event); status.Code(err) != codes.PermissionDenied {
		t.Fatal("watch code", err)
	}
	up, err := conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true}, "/application.ApplicationService/GetManifestsWithFiles")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := up.SendMsg(map[string]int{"index": i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := up.CloseSend(); err != nil {
		t.Fatal(err)
	}
	var out struct{ Count int }
	if err := up.RecvMsg(&out); err != nil || out.Count != 3 {
		t.Fatal("upload", out, err)
	}
	w = watch("wait")
	if _, err := w.Header(); err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.RecvMsg(&event); err == nil || err == io.EOF {
		t.Fatal("active stream not cancelled when connection closed", err)
	}
}
