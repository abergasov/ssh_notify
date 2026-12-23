package internal

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var (
	ipReg     = regexp.MustCompile(`([0-9]{1,3}[\.]){3}[0-9]{1,3}`)
	acceptReg = regexp.MustCompile(`sshd[[0-9]+]:.Accepted`)
)

const JournaldSSHLogFile = "journald"

func Tail(filename string) {
	skipRows := true
	for {
		tailUntilRotate(filename, &skipRows)
		time.Sleep(time.Second)
	}
}

func TailJournal() error {
	cmd := exec.Command("journalctl",
		"--follow",
		"--lines=0",
		"--no-pager",
		"--output=cat",
		"_UID=0",
		"_COMM=sshd",
		"_COMM=sshd-session",
		"_COMM=sshd-auth",
	)
	cmd.Stderr = os.Stderr
	output, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open journalctl output: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start journalctl: %w", err)
	}
	LogMessage("ssh notify service started", "server: "+conf.ServerName)

	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		searchJournalMatch(scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("read journalctl output: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("journalctl exited: %w", err)
	}
	return errors.New("journalctl exited unexpectedly")
}

func tailUntilRotate(fileName string, skipRows *bool) {
	f, err := os.Open(fileName)
	if err != nil {
		LogMessage(err.Error(), "impossible open log file", fileName)
		*skipRows = false
		return
	}
	defer f.Close()
	r := bufio.NewReader(f)
	info, err := f.Stat()
	if err != nil {
		LogMessage(err.Error(), "impossible get init file info", fileName)
		return
	}
	oldSize := info.Size()
	for {
		for {
			line, _, err := r.ReadLine()
			if err == io.EOF {
				break
			}
			if err != nil {
				LogMessage(err.Error(), "impossible read log file", fileName)
				return
			}
			if *skipRows {
				continue
			}
			searchMatch(string(line))
		}
		pos, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			LogMessage(err.Error(), "impossible get log position", fileName)
			return
		}
		for {
			*skipRows = false
			time.Sleep(time.Second)
			newInfo, err := f.Stat()
			if err != nil {
				LogMessage(err.Error(), "impossible get file info", fileName)
				return
			}
			newSize := newInfo.Size()
			if newSize == oldSize {
				if checkFileMoved(fileName, info) {
					println("files are not equal, reopen file")
					return
				}
				continue
			}
			if newSize < oldSize {
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					LogMessage(err.Error(), "impossible seek log file", fileName)
					return
				}
			} else if _, err := f.Seek(pos, io.SeekStart); err != nil {
				LogMessage(err.Error(), "impossible seek log file", fileName)
				return
			}
			r = bufio.NewReader(f)
			oldSize = newSize
			break
		}
	}
}

func checkFileMoved(fileName string, info os.FileInfo) bool {
	//println("checking file changed")
	infoNew, err := os.Stat(fileName)
	if err != nil {
		return true
	}
	//inoOld := getFileIno(info)
	//inoNew := getFileIno(infoNew)
	return !os.SameFile(info, infoNew)
}

func searchMatch(row string) {
	if !acceptReg.MatchString(row) {
		return
	}
	processAcceptedLogin(row)
}

func searchJournalMatch(row string) {
	if !strings.HasPrefix(row, "Accepted ") {
		return
	}
	processAcceptedLogin(row)
}

func processAcceptedLogin(row string) {
	log.Print("Found matches in auth log", row)
	var titleMsg string
	if len(conf.KnownIps) > 0 {
		titleMsg = "UNKNOWN IP login on server"
		if ipReg.MatchString(row) {
			connectedIp := strings.TrimSpace((ipReg.FindAllString(row, -1))[0])
			if knownServerName, ok := conf.KnownIps[connectedIp]; ok {
				titleMsg = knownServerName + " login on server"
			}
		}
	} else {
		titleMsg = "New server login"
	}
	LogMessage(titleMsg, conf.ServerName, row)
}
