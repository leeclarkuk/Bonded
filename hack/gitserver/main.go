// Command gitserver serves the git repositories under GIT_PROJECT_ROOT
// over smart HTTP, read-only, so a local Argo CD can sync the demo without
// a public repository. It wraps git-http-backend.
package main

import (
	"log"
	"net/http"
	"net/http/cgi"
	"os"
	"strings"
	"time"
)

func main() {
	root := os.Getenv("GIT_PROJECT_ROOT")
	if root == "" {
		root = "/srv/git"
	}
	backend := os.Getenv("GIT_HTTP_BACKEND")
	if backend == "" {
		backend = "/usr/libexec/git-core/git-http-backend"
	}
	h := &cgi.Handler{
		Path: backend,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Clones and fetches only: GETs, and POSTs to git-upload-pack.
		uploadPack := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack")
		if r.Method != http.MethodGet && !uploadPack {
			http.Error(w, "read-only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
	log.Println("serving", root, "on :8080")
	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
