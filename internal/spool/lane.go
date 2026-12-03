package spool

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type Lane struct {
	Account  string
	NoPerson bool
	Lost     string
}

func LaneOf(account string, serverKey bool) Lane {
	switch {
	case serverKey:
		return Lane{NoPerson: true}
	case account == "":
		return Lane{Lost: sendas.LostSignedOut}
	case account == sendas.AccountUnreadable:
		return Lane{Lost: sendas.LostUnreadable}
	}
	return Lane{Account: account}
}

func tagged(e Event) bool { return e.Account != "" || e.NoPerson }

const lossesDir = "losses"

const LossWindow = MaxAge

type lossLine struct {
	Reason string    `json:"reason"`
	Count  int       `json:"count"`
	Time   time.Time `json:"time"`
}

func (s *Spool) CountLost(reason string, n int) error {
	if n <= 0 {
		return nil
	}
	dir := filepath.Join(s.dir, lossesDir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	now := time.Now().UTC()
	f, err := os.OpenFile(filepath.Join(dir, now.Format(time.DateOnly)+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, fileMode)
	if err != nil {
		return err
	}
	_, err = f.Write(EncodeLoss(reason, n, now))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	pruneLosses(dir, now)
	return err
}

func EncodeLoss(reason string, n int, at time.Time) []byte {
	line, _ := json.Marshal(lossLine{Reason: reason, Count: n, Time: at.UTC()})
	return append(line, '\n')
}

func (s *Spool) ImportLosses(path, id string) error {
	dir := filepath.Join(s.dir, lossesDir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	dst := filepath.Join(dir, importedPrefix+id+".jsonl")
	if os.Rename(path, dst) == nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := config.WriteFileAtomic(dst, data, fileMode); err != nil {
		return err
	}
	return os.Remove(path)
}

const importedPrefix = "imported~"

func (s *Spool) PruneLosses(now time.Time) {
	pruneLosses(filepath.Join(s.dir, lossesDir), now)
}

func pruneLosses(dir string, now time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		day, err := time.Parse(time.DateOnly, strings.TrimSuffix(e.Name(), ".jsonl"))
		if info, ierr := e.Info(); err != nil && ierr == nil && strings.HasPrefix(e.Name(), importedPrefix) {
			day, err = info.ModTime(), nil
		}
		if err == nil && now.Sub(day) > LossWindow+24*time.Hour {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

const lossesReportedFile = "reported.json"

func TakeNewLosses(dir string) (map[string]int, error) {
	ldir := filepath.Join(dir, lossesDir)
	read := map[string]int64{}
	if data, err := os.ReadFile(filepath.Join(ldir, lossesReportedFile)); err == nil {
		_ = json.Unmarshal(data, &read)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	entries, err := os.ReadDir(ldir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	counts, next := map[string]int{}, map[string]int64{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(ldir, e.Name()))
		if err != nil {
			return nil, err
		}
		from := min(read[e.Name()], int64(len(data)))
		whole := from + int64(bytes.LastIndexByte(data[from:], '\n')+1)
		for line := range bytes.Lines(data[from:whole]) {
			var l lossLine
			if json.Unmarshal(line, &l) == nil && l.Reason != "" && l.Count > 0 {
				counts[l.Reason] += l.Count
			}
		}
		next[e.Name()] = whole
	}
	if err := config.WriteJSON(filepath.Join(ldir, lossesReportedFile), next, fileMode); err != nil {
		return nil, err
	}
	return counts, nil
}

type Losses struct {
	Counts map[string]int
	Last   time.Time
}

func ReadLosses(dir string, now time.Time) (Losses, error) {
	l := Losses{Counts: map[string]int{}}
	entries, err := os.ReadDir(filepath.Join(dir, lossesDir))
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		f, err := os.Open(filepath.Join(dir, lossesDir, e.Name()))
		if err != nil {
			return l, err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var line lossLine
			if json.Unmarshal(sc.Bytes(), &line) != nil || line.Reason == "" || line.Count <= 0 || now.Sub(line.Time) > LossWindow {
				continue
			}
			l.Counts[line.Reason] += line.Count
			if line.Time.After(l.Last) {
				l.Last = line.Time
			}
		}
		f.Close()
	}
	return l, nil
}
