package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	listenAddr = "127.0.0.1:7680"
	ttydPort   = "7681"
)

var validSession = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type session struct {
	Name     string
	Windows  string
	Attached string
}

var page = template.Must(template.New("index").Parse(`<!doctype html>
<html>
<head>
<meta name="viewport"
      content="width=device-width, initial-scale=1, viewport-fit=cover">
<title>tmux</title>
<style>
body {
	font: 20px system-ui, sans-serif;
	max-width: 600px;
	margin: 24px auto;
	padding: 0 16px;
	background: #111;
	color: #eee;
}
h1 {
	font-size: 28px;
}
a {
	display: block;
	padding: 18px;
	margin: 12px 0;
	background: #222;
	border-radius: 12px;
	color: #fff;
	text-decoration: none;
}
.meta {
	font-size: 14px;
	color: #aaa;
	margin-top: 4px;
}
</style>
</head>
<body>

<h1>tmux sessions</h1>

{{range .}}
<a href="/terminal/?arg={{urlquery .Name}}">
	{{.Name}}
	<div class="meta">
		{{.Windows}} window{{if ne .Windows "1"}}s{{end}}
		· {{.Attached}} attached
	</div>
</a>
{{else}}
<p>No tmux sessions.</p>
{{end}}

</body>
</html>`))

func main() {
	// ttyd invokes this same executable in "attach" mode.
	if len(os.Args) > 1 && os.Args[1] == "attach" {
		attach()
		return
	}

	if _, err := exec.LookPath("ttyd"); err != nil {
		log.Fatal("ttyd not found in PATH")
	}

	if _, err := exec.LookPath("tmux"); err != nil {
		log.Fatal("tmux not found in PATH")
	}

	self, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}

	//
	// Start ttyd.
	//
	// -a lets ?arg=careme become:
	//
	//     tmuxweb attach careme
	//
	ttyd := exec.Command(
		"ttyd",
		"-W",
		"-i", "lo",
		"-p", ttydPort,
		"-a",
		"-t", "fontSize=22",
		self, "attach",
	)

	ttyd.Stdout = os.Stdout
	ttyd.Stderr = os.Stderr

	if err := ttyd.Start(); err != nil {
		log.Fatalf("start ttyd: %v", err)
	}

	log.Printf("ttyd pid %d on 127.0.0.1:%s",
		ttyd.Process.Pid, ttydPort)

	ttydDone := make(chan error, 1)

	go func() {
		ttydDone <- ttyd.Wait()
	}()

	//
	// Proxy /terminal/* to ttyd.
	//
	target, _ := url.Parse("http://127.0.0.1:" + ttydPort)
	proxy := httputil.NewSingleHostReverseProxy(target)

	mux := http.NewServeMux()

	mux.Handle(
		"/terminal/",
		http.StripPrefix("/terminal", proxy),
	)

	mux.HandleFunc("/", index)

	server := &http.Server{
		Addr:    listenAddr,
		Handler: mux,
	}

	go func() {
		log.Printf("dashboard: http://%s", listenAddr)

		if err := server.ListenAndServe(); err != nil &&
			err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	select {
	case <-ctx.Done():

	case err := <-ttydDone:
		log.Fatalf("ttyd exited: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = server.Shutdown(shutdownCtx)

	if ttyd.Process != nil {
		_ = ttyd.Process.Signal(syscall.SIGTERM)
	}
}

func index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	out, err := exec.Command(
		"tmux",
		"list-sessions",
		"-F",
		"#{session_name}\t#{session_windows}\t#{session_attached}",
	).Output()
	if err != nil {
		// tmux returns nonzero if there are no sessions.
		out = nil
	}

	var sessions []session

	for _, line := range strings.Split(
		strings.TrimSpace(string(out)), "\n",
	) {
		if line == "" {
			continue
		}

		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			continue
		}

		sessions = append(sessions, session{
			Name:     fields[0],
			Windows:  fields[1],
			Attached: fields[2],
		})
	}

	if err := page.Execute(w, sessions); err != nil {
		http.Error(
			w,
			err.Error(),
			http.StatusInternalServerError,
		)
	}
}

func attach() {
	//
	// ttyd appends URL arguments to our command.
	//
	// We require exactly one, and validate it. This avoids someone
	// doing:
	//
	//   ?arg=foo&arg=-d&arg=...
	//
	if len(os.Args) != 3 ||
		!validSession.MatchString(os.Args[2]) {
		fmt.Fprintln(os.Stderr, "invalid tmux session")
		os.Exit(2)
	}

	tmux, err := exec.LookPath("tmux")
	if err != nil {
		log.Fatal(err)
	}

	// Replace ourselves with tmux.
	err = syscall.Exec(
		tmux,
		[]string{
			"tmux",
			"new-session",
			"-A",
			"-s",
			os.Args[2],
		},
		os.Environ(),
	)
	if err != nil {
		log.Fatal(err)
	}
}
