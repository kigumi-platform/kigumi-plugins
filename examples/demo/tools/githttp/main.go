// Command githttp serves git repositories over HTTP for the demo, read-only,
// the way a git host would: git http-backend behind net/http/cgi. It serves
// the repositories under -root that have a git-daemon-export-ok file.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/cgi"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8091", "address to serve on")
	root := flag.String("root", ".", "folder holding the repositories")
	flag.Parse()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		log.Fatalf("git not found: %v", err)
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		log.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + abs},
	}
	// Reading only: pushes need a receive-pack request, which is refused.
	http.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack" {
			http.Error(w, "read-only", http.StatusForbidden)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	log.Printf("serving git repositories in %s on http://%s", abs, *listen)
	log.Fatal(http.ListenAndServe(*listen, nil))
}
