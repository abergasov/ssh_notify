package internal

import (
	"io/ioutil"
	"path/filepath"
	"testing"
)

func TestReadConfParsesUnterminatedFinalLine(t *testing.T) {
	fileName := filepath.Join(t.TempDir(), "ssh_notify.conf")
	if err := ioutil.WriteFile(fileName, []byte("not a setting\n=also ignored\nSSHLogFile = journald"), 0600); err != nil {
		t.Fatal(err)
	}

	config := readConf(fileName)
	if got := (*config)["SSHLogFile"]; got != "journald" {
		t.Fatalf("SSHLogFile = %q, want %q", got, "journald")
	}
	if _, ok := (*config)[""]; ok {
		t.Fatal("readConf() stored an entry with an empty key")
	}
}
