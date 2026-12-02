// waitlogin.go is `s5n wait-login`: the wait for the box's login before an app that treats an
// unreachable one as fatal. A wait that runs out exits 0 with one line for the pod: Helm's wait
// and box's crash gate read only a Running pod's app containers, so a stuck wait says nothing.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// oidcDiscoveryPath is where an issuer publishes its configuration (OpenID Connect
	// Discovery 1.0).
	oidcDiscoveryPath = "/.well-known/openid-configuration"
	// loginEvery is how often the wait asks, and loginTimeout how long one answer may take.
	loginEvery   = time.Second
	loginTimeout = 5 * time.Second
	// loginMessageMax bounds the one line left behind: the kubelet keeps it and box's
	// status row prints it.
	loginMessageMax = 200
)

func runWaitLogin(args []string) error {
	return waitLogin(args, os.Stdout, os.Stderr, loginClient(), loginEvery)
}

// loginClient is the wait's own client: no proxy from the pod's environment, since one
// there would make the answer someone else's, and a timeout so a login that accepts and
// never answers cannot hold the wait.
func loginClient() *http.Client {
	return &http.Client{Timeout: loginTimeout, Transport: &http.Transport{Proxy: nil}}
}

// waitLogin is runWaitLogin without the process: a test hands it a client it trusts and a
// pause between asks, so the retry path runs in milliseconds.
func waitLogin(args []string, stdout, stderr io.Writer, client *http.Client, every time.Duration) error {
	fs := flag.NewFlagSet("wait-login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	issuer := fs.String("issuer", "", "the login's issuer URL, e.g. https://box.example.com/auth")
	wait := fs.Duration("for", 3*time.Minute, "how long to wait for the login before letting the app start")
	messageFile := fs.String("message-file", "/dev/termination-log", "file to leave the one line a timeout is read from (empty: write none)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkIssuer(*issuer); err != nil {
		return err
	}
	deadline := time.Now().Add(*wait)
	last := ""
	for {
		reason, answered := loginAnswers(client, *issuer)
		if answered {
			fmt.Fprintf(stdout, "the login at %s answers\n", *issuer)
			return nil
		}
		last = reason
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(every)
	}
	line := loginMessage(*issuer, *wait, last)
	if *messageFile != "" {
		// The kubelet's own file: its one line is what the pod's status says the wait was for.
		if err := os.WriteFile(*messageFile, []byte(line+"\n"), 0o644); err != nil { //nolint:forbidigo // the kubelet's own file in this pod
			fmt.Fprintf(stderr, "s5n wait-login: %s: %v\n", *messageFile, err)
		}
	}
	fmt.Fprintln(stdout, line)
	return nil
}

// checkIssuer refuses what cannot be asked: a flag with no address is a mistyped install,
// not a login that is late.
func checkIssuer(issuer string) error {
	if strings.TrimSpace(issuer) == "" {
		return fmt.Errorf("--issuer: name the login's issuer URL, e.g. https://box.example.com/auth")
	}
	u, err := url.Parse(issuer)
	if err != nil {
		return fmt.Errorf("--issuer %q: %w", issuer, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("--issuer %q: the scheme is %q, want https or http", issuer, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("--issuer %q: no host", issuer)
	}
	return nil
}

// loginAnswers asks the discovery document once: answered when it is 200 and names this
// issuer, the checks go-oidc makes when it builds a provider, which is what FileBrowser
// does at start.
func loginAnswers(client *http.Client, issuer string) (string, bool) {
	resp, err := client.Get(strings.TrimSuffix(issuer, "/") + oidcDiscoveryPath)
	if err != nil {
		return "the request failed: " + causeLine(err), false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("status %d", resp.StatusCode), false
	}
	var doc struct {
		Issuer string `json:"issuer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return "the discovery document is not JSON", false
	}
	if doc.Issuer != issuer {
		return fmt.Sprintf("the discovery document names %q", doc.Issuer), false
	}
	return "", true
}

// causeLine is an error as one line without net/http's URL wrapper: the message names the
// cause, not the address it already printed.
func causeLine(err error) string {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	return strings.Join(strings.Fields(err.Error()), " ")
}

// loginMessage is the one line a wait that ran out leaves: the address, how long and the
// last reason, trimmed to what a status row reads.
func loginMessage(issuer string, waited time.Duration, reason string) string {
	line := fmt.Sprintf("the login at %s did not answer in %s: %s", issuer, waited, reason)
	if len(line) > loginMessageMax {
		line = strings.ToValidUTF8(line[:loginMessageMax-len("…")], "") + "…"
	}
	return line
}
