package modules

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type checkpoint struct {
	Ticket   string              `json:"ticket"`
	Child    string              `json:"child"`
	Cwd      string              `json:"cwd"`
	Digest   string              `json:"digest"`
	Progress map[string][]string `json:"progress"`
	Phase    string              `json:"phase"`
}

var ticketPattern = regexp.MustCompile(`^(?:(?:direct|review)\.cx|(?:codex|antigravity)\.(?:dev|audit))-[1-9][0-9]*\.[0-9a-f]{32}$`)
var childPattern = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")

func digest(cwd string, extra []string) (string, error) {
	g := gitRepo{dir: cwd}
	hash := sha256.New()
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"ls-files", "--stage", "-z", "--", "."}, {"ls-files", "--others", "--exclude-standard", "-z", "--", "."}, {"diff", "--relative", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", "HEAD", "--", "."}} {
		data, e := g.run(nil, args...)
		if e != nil {
			return "", e
		}
		if len(data) > 4<<20 {
			return "", errors.New("large file list requires separate review")
		}
		fmt.Fprintf(hash, "%x", sha256.Sum256(data))
		if args[0] == "diff" || args[1] == "--others" {
			extra = append(slices.Clone(extra), names(data)...)
		}
	}
	slices.Sort(extra)
	for _, name := range slices.Compact(extra) {
		file, e := safeFile(cwd, name)
		if e != nil {
			return "", e
		}
		fmt.Fprintf(hash, "%q", name)
		st, e := os.Lstat(file)
		if os.IsNotExist(e) {
			fmt.Fprint(hash, "missing")
			continue
		}
		if e != nil {
			return "", e
		}
		if !st.Mode().IsRegular() || st.Size() > 64<<20 {
			return "", fmt.Errorf("review special or large file %s separately", name)
		}
		data, e := os.ReadFile(file)
		if e != nil {
			return "", e
		}
		fmt.Fprintf(hash, "%o%x", st.Mode(), sha256.Sum256(data))
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// The host checks task and child identities and confirms shutdown. A local
// checkpoint alone can never authorize stopping an agent or dispatching work.
func handoff(home, cwd string, args []string, in io.Reader, out io.Writer) error {
	if len(args) < 2 || !ticketPattern.MatchString(args[1]) {
		return errors.New("usage: duet handoff checkpoint TICKET CHILD --paused | status TICKET | verify TICKET | finish TICKET CHILD")
	}
	dir := filepath.Join(home, "state-go", "handoff")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	path := filepath.Join(dir, args[1]+".json")
	real, e := filepath.EvalSymlinks(cwd)
	if e != nil {
		return e
	}
	var c checkpoint
	if args[0] == "checkpoint" {
		if len(args) != 4 || args[3] != "--paused" || !childPattern.MatchString(args[2]) {
			return errors.New("require exact child ID and explicit --paused")
		}
		data, e := io.ReadAll(io.LimitReader(in, 24001))
		if e != nil {
			return e
		}
		if len(data) > 24000 || json.Unmarshal(data, &c.Progress) != nil || len(c.Progress) != 5 {
			return errors.New("expected a checkpoint JSON object of at most 24000 bytes")
		}
		for _, field := range []string{"done", "remaining", "checks", "updates", "files"} {
			values := c.Progress[field]
			if values == nil {
				return fmt.Errorf("missing %s array", field)
			}
			for _, s := range values {
				if strings.TrimSpace(s) == "" {
					return fmt.Errorf("empty %s item", field)
				}
			}
		}
		c.Cwd = real
		c.Child = args[2]
		c.Ticket = args[1]
		c.Phase = "host_confirmation_required"
		c.Digest, e = digest(real, c.Progress["files"])
		if e != nil {
			return e
		}
		if len(c.Progress["remaining"]) == 0 {
			c.Phase = "check_delivery"
		}
		if e = writeExclusive(path, c); e != nil {
			return e
		}
	} else {
		if e = read(path, &c); e != nil {
			return e
		}
		if c.Ticket != args[1] || !childPattern.MatchString(c.Child) || c.Cwd != real {
			return errors.New("checkpoint identity mismatch")
		}
		switch args[0] {
		case "status", "verify":
			if len(args) != 2 {
				return errors.New("expected ticket only")
			}
			if args[0] == "verify" {
				current, e := digest(real, c.Progress["files"])
				if e != nil {
					return e
				}
				if current != c.Digest {
					return errors.New("working tree changed since checkpoint")
				}
			}
		case "finish":
			if len(args) != 3 || args[2] != c.Child {
				return errors.New("child mismatch")
			}
			if e = writeExclusive(path+".finished", c.Child); e != nil && !os.IsExist(e) {
				return e
			}
		default:
			return errors.New("host must confirm agent health, shutdown, scope and dispatch")
		}
		if _, e = os.Lstat(path + ".finished"); e == nil {
			c.Phase = "closed"
		}
	}
	return json.NewEncoder(out).Encode(c)
}

func Checkpoint(home, cwd, ticket, child string, progress json.RawMessage) (map[string][]string, error) {
	var b strings.Builder
	args := []string{"verify", ticket}
	if progress != nil {
		args = []string{"checkpoint", ticket, child, "--paused"}
	}
	if err := handoff(home, cwd, args, strings.NewReader(string(progress)), &b); err != nil {
		return nil, err
	}
	var c checkpoint
	if json.Unmarshal([]byte(b.String()), &c) != nil || c.Child != child || c.Phase == "closed" {
		return nil, errors.New("closed or mismatched checkpoint")
	}
	return c.Progress, nil
}
func ValidHandoff(ticket, child string) bool {
	return ticketPattern.MatchString(ticket) && childPattern.MatchString(child)
}
