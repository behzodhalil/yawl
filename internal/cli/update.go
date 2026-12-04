package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"
)

var updatePoll = 2 * time.Second

const updateWait = 4 * time.Minute

type updateResult struct {
	From, To, Outcome, Reason string
	At                        int64
}

type updateState struct {
	Current  string
	Checking bool
	Result   *updateResult
}

func (r *updateResult) failed(version string, stale *updateResult) bool {
	return r != nil && r.To == version && r.Outcome != "ok" && (stale == nil || r.At != stale.At)
}

func (r *updateResult) err() error {
	if r.Outcome == "rolled_back" {
		return fmt.Errorf("the update to v%s did not come up; the panel went back to v%s: %s", r.To, r.From, r.Reason)
	}
	return fmt.Errorf("the update to v%s was not confirmed: %s", r.To, r.Reason)
}

func updateCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	version := fs.String("version", "", "release to move to (default: the latest)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var before updateState
	if err := c.do(ctx, "GET", "/api/update", nil, &before); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"version": strings.TrimPrefix(*version, "v")})
	var out struct{ Version string }
	if err := c.do(ctx, "POST", "/api/update", body, &out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Updating to v%s. The panel restarts; apps keep running.\n", out.Version)
	said := false
	deadline := time.Now().Add(updateWait)
	for time.Now().Before(deadline) {
		time.Sleep(updatePoll)
		var st updateState
		if c.do(ctx, "GET", "/api/update", nil, &st) != nil {
			continue
		}
		if st.Result.failed(out.Version, before.Result) {
			return st.Result.err()
		}
		if st.Current != out.Version {
			continue
		}
		if !st.Checking {
			fmt.Fprintf(stdout, "The panel runs v%s.\n", out.Version)
			return nil
		}
		if !said {
			said = true
			fmt.Fprintf(stdout, "Checking v%s stays up before calling it done.\n", out.Version)
		}
	}
	return errors.New("the panel did not settle on the new version within 4 minutes; check `journalctl -u yawl-server`")
}
