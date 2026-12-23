package internal

import (
	"bytes"
	"io"
	"io/ioutil"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTailUntilRotateProcessesReplacementAfterRotationGap(t *testing.T) {
	directory := t.TempDir()
	fileName := filepath.Join(directory, "auth.log")
	historical := "sshd[1]: Accepted publickey for old from 10.0.0.1 port 22\n"
	if err := ioutil.WriteFile(fileName, []byte(historical), 0600); err != nil {
		t.Fatal(err)
	}

	oldConf, oldOutput, oldFlags := conf, log.Writer(), log.Flags()
	defer func() {
		conf = oldConf
		log.SetOutput(oldOutput)
		log.SetFlags(oldFlags)
	}()
	conf = &Config{KnownIps: make(map[string]string)}
	var output bytes.Buffer
	log.SetOutput(&output)
	log.SetFlags(0)

	skipRows := true
	done := make(chan struct{})
	go func() {
		tailUntilRotate(fileName, &skipRows)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.Rename(fileName, filepath.Join(directory, "auth.log.1")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("tailUntilRotate() did not return while the replacement file was absent")
	}
	if skipRows {
		t.Fatal("tailUntilRotate() kept skipping records after the original file reached EOF")
	}

	replacement := "sshd[2]: Accepted publickey for new from 10.0.0.2 port 22\n"
	if err := ioutil.WriteFile(fileName, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	done = make(chan struct{})
	go func() {
		tailUntilRotate(fileName, &skipRows)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if err := os.Rename(fileName, filepath.Join(directory, "auth.log.2")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("tailUntilRotate() did not return after the replacement rotated")
	}

	got := output.String()
	if !strings.Contains(got, "new from 10.0.0.2") {
		t.Fatalf("replacement record was not processed: %s", got)
	}
	if strings.Contains(got, "old from 10.0.0.1") {
		t.Fatalf("startup history was processed: %s", got)
	}
}

func setTestEnv(t *testing.T, key, value string) {
	t.Helper()
	oldValue, set := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if set {
			_ = os.Setenv(key, oldValue)
			return
		}
		_ = os.Unsetenv(key)
	})
}

func journalctlScript(t *testing.T, output string) string {
	t.Helper()
	directory := t.TempDir()
	outputFile := filepath.Join(directory, "output")
	argsFile := filepath.Join(directory, "args")
	if err := ioutil.WriteFile(outputFile, []byte(output), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ioutil.WriteFile(filepath.Join(directory, "journalctl"), []byte("#!/bin/sh\nprintf '%s\n' \"$@\" > \"$JOURNAL_ARGS\"\n/bin/cat \"$JOURNAL_OUTPUT\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	setTestEnv(t, "JOURNAL_ARGS", argsFile)
	setTestEnv(t, "JOURNAL_OUTPUT", outputFile)
	setTestEnv(t, "PATH", directory)
	return argsFile
}

func TestTailJournalUsesJournaldFiltersAndProcessesRawMessages(t *testing.T) {
	argsFile := journalctlScript(t, "Accepted publickey for alice from 203.0.113.1 port 22 ssh2\nFailed password for alice from 203.0.113.1 port 22 ssh2\nunrelated service message\n")
	oldConf, oldClient, oldURL := conf, notificationClient, slackAPIURL
	defer func() { conf, notificationClient, slackAPIURL = oldConf, oldClient, oldURL }()
	conf = &Config{
		ServerName:   "journal-server",
		KnownIps:     map[string]string{"203.0.113.1": "PersonalVPN"},
		SlackToken:   "token",
		SlackChannel: "channel",
	}
	messages := make(chan string, 2)
	notificationClient = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		body, err := ioutil.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		messages <- values.Get("text")
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader("{\"ok\":true}")), Header: make(http.Header)}, nil
	})}
	slackAPIURL = "http://slack.test"

	err := TailJournal()
	if err == nil || !strings.Contains(err.Error(), "unexpectedly") {
		t.Fatalf("TailJournal() error = %v, want unexpected exit", err)
	}
	args, err := ioutil.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := "--follow\n--lines=0\n--no-pager\n--output=cat\n_UID=0\n_COMM=sshd\n_COMM=sshd-session\n_COMM=sshd-auth\n"
	if string(args) != wantArgs {
		t.Fatalf("journalctl args = %q, want %q", args, wantArgs)
	}
	wantMessages := map[string]bool{
		"ssh notify service started\nserver: journal-server":                                                      true,
		"PersonalVPN login on server\njournal-server\nAccepted publickey for alice from 203.0.113.1 port 22 ssh2": true,
	}
	for i := 0; i < 2; i++ {
		select {
		case message := <-messages:
			if !wantMessages[message] {
				t.Fatalf("unexpected notification: %q", message)
			}
			delete(wantMessages, message)
		case <-time.After(time.Second):
			t.Fatal("journal start and matching raw message did not send notifications")
		}
	}
	select {
	case message := <-messages:
		t.Fatalf("unexpected notification for nonmatching journal message: %q", message)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestTailJournalReturnsStartError(t *testing.T) {
	setTestEnv(t, "PATH", t.TempDir())
	oldConf, oldClient := conf, notificationClient
	defer func() { conf, notificationClient = oldConf, oldClient }()
	conf = &Config{ServerName: "journal-server", SlackToken: "token", SlackChannel: "channel"}
	called := make(chan struct{}, 1)
	notificationClient = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		called <- struct{}{}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader("{\"ok\":true}")), Header: make(http.Header)}, nil
	})}

	err := TailJournal()
	if err == nil || !strings.Contains(err.Error(), "start journalctl") {
		t.Fatalf("TailJournal() error = %v, want start error", err)
	}
	select {
	case <-called:
		t.Fatal("sent a startup notification after journalctl failed to start")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestTailJournalReturnsScannerError(t *testing.T) {
	journalctlScript(t, strings.Repeat("x", 70000))
	oldConf := conf
	defer func() { conf = oldConf }()
	conf = &Config{}

	err := TailJournal()
	if err == nil || !strings.Contains(err.Error(), "read journalctl output") {
		t.Fatalf("TailJournal() error = %v, want scanner error", err)
	}
}

func TestTailJournalReturnsChildExitError(t *testing.T) {
	directory := t.TempDir()
	if err := ioutil.WriteFile(filepath.Join(directory, "journalctl"), []byte("#!/bin/sh\nexit 7\n"), 0755); err != nil {
		t.Fatal(err)
	}
	setTestEnv(t, "PATH", directory)
	oldConf := conf
	defer func() { conf = oldConf }()
	conf = &Config{}

	err := TailJournal()
	if err == nil || !strings.Contains(err.Error(), "journalctl exited") {
		t.Fatalf("TailJournal() error = %v, want child exit error", err)
	}
}
