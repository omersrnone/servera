package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/compose"
	"github.com/servera-build/servera/internal/words"
)

// The switch of a move from Dokploy (ADR 0125). It is the cutover of a move from Railway, but the data is
// read by a command that a person runs on Dokploy's server. Nothing stops there before that command runs:
// its script says that it does, Servera then stops the apps through Dokploy's API, and the script waits for
// that before it reads anything.

// moveSwitch is a switch that waits for its command or copies with it. moveSends.mu guards it.
type moveSwitch struct {
	halt  []string // the script's lines that see to it that the apps stopped
	send  *moveSend
	token []byte    // hash of the one that its script asks with
	ran   bool      // the script runs
	ready bool      // the apps were stopped: the script may read
	seen  time.Time // when something last came from the script
	ended error     // why it goes no further
}

var errMoveCancelled = errors.New("it was cancelled")

// endSends ends the commands that were made for an environment, with what they still send, and the switch
// that waits for one. A command left over would write over what is written here after the switch.
func (s *Server) endSends(project, env uuid.UUID, why string) {
	for _, it := range s.sends.drop(project, env) {
		if it.receiving() {
			it.fail(s, why)
		}
	}
	s.sends.mu.Lock()
	delete(s.sends.switches, env)
	s.sends.mu.Unlock()
	if _, err := s.store.UpdateMigration(context.Background(), project, func(m *Migration) error {
		m.env(env).Command = nil
		return nil
	}); err != nil {
		s.log.Warn("migration: end the command", "err", err)
	}
}

func (m *moveSends) begin(env uuid.UUID, halt []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.switches == nil {
		m.switches = map[uuid.UUID]*moveSwitch{}
	}
	m.switches[env] = &moveSwitch{halt: halt}
}

// end stops a switch that has not changed DNS yet; it then puts back what it did.
func (m *moveSends) end(env uuid.UUID, why error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	sw := m.switches[env]
	if sw == nil {
		return false
	}
	if sw.ended == nil {
		sw.ended = why
	}
	return true
}

// waiting is the switch of an environment whose command has not run yet.
func (m *moveSends) waiting(env uuid.UUID) *moveSwitch {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sw := m.switches[env]; sw != nil && !sw.ran && sw.ended == nil {
		return sw
	}
	return nil
}

// switchOf finds the switch whose command has this token.
func (m *moveSends) switchOf(token string) (uuid.UUID, *moveSwitch) {
	for env, sw := range m.switches {
		if isToken(token, sw.token) {
			return env, sw
		}
	}
	return uuid.Nil, nil
}

// GET /api/move/switch: whether the script may read: 202 not yet, 204 yes, 410 never.
func (s *Server) moveSwitchReady(w http.ResponseWriter, r *http.Request) {
	s.sends.mu.Lock()
	_, sw := s.sends.switchOf(bearer(r))
	code := http.StatusGone
	if sw != nil && sw.ended == nil {
		// From here on the script is not given out any more. It may be until then: sudo may have refused to run it.
		sw.ran, sw.send.begun, sw.seen = true, true, time.Now()
		if code = http.StatusAccepted; sw.ready {
			code = http.StatusNoContent
		}
	}
	s.sends.mu.Unlock()
	w.WriteHeader(code)
}

// DELETE /api/move/switch: the script stopped before it had sent everything, and why.
func (s *Server) moveSwitchStopped(w http.ResponseWriter, r *http.Request) {
	said, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 2000))
	s.sends.mu.Lock()
	env, sw := s.sends.switchOf(bearer(r))
	s.sends.mu.Unlock()
	if sw != nil {
		why := strings.Join(strings.Fields(string(said)), " ")
		if why == "" {
			why = "the command on Dokploy's server was stopped"
		}
		s.sends.end(env, errors.New(words.Cut(why, 600)))
	}
	w.WriteHeader(http.StatusNoContent)
}

// awaitSwitch looks at the switch every second until done says so.
func (j *cutoverJob) awaitSwitch(ctx context.Context, done func(sw *moveSwitch) (bool, error)) error {
	for {
		j.s.sends.mu.Lock()
		sw := j.s.sends.switches[j.envID]
		err := errMoveCancelled
		ok := false
		if sw != nil {
			if err = sw.ended; err == nil {
				ok, err = done(sw)
			}
		}
		j.s.sends.mu.Unlock()
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(moveSwitchLook):
		}
	}
}

// moveSwitchLook is how often a switch looks at how far its command is.
var moveSwitchLook = time.Second

// awaitCommand waits until the person has run the command.
func (j *cutoverJob) awaitCommand(ctx context.Context) error {
	until := time.Now().Add(moveCommandTTL)
	return j.awaitSwitch(ctx, func(sw *moveSwitch) (bool, error) {
		if !sw.ran && time.Now().After(until) {
			return false, errors.New("the command was not run within the hour")
		}
		return sw.ran, nil
	})
}

// awaitCopies lets the script read, and waits until all it sends is in place.
func (j *cutoverJob) awaitCopies(ctx context.Context) error {
	return j.awaitSwitch(ctx, func(sw *moveSwitch) (bool, error) {
		sw.ready = true
		arrived, placed := true, true
		for _, it := range sw.send.items {
			it.mu.Lock()
			err := it.err
			arrived, placed = arrived && it.ended.Load(), placed && it.finished
			it.mu.Unlock()
			if err != nil {
				return false, fmt.Errorf("could not copy %s (%w)", it.name(), err)
			}
		}
		if !arrived && time.Since(sw.seen) > moveQuiet {
			return false, errors.New("nothing more came from Dokploy's server")
		}
		return placed, nil
	})
}

// dokployApp is what is stopped and started on Dokploy for a service: "application:<id>", or
// "compose:<id>" for the stack it is in.
func dokployApp(ms MigrationService) string {
	if id, _, ok := strings.Cut(ms.SourceID, "/"); ok {
		return "compose:" + id
	}
	return "application:" + ms.SourceID
}

// pauseDokploy stops the environment's apps on Dokploy, recording each one so it can be started again.
// Stopping a stack there stops its databases too, which the copy still needs: with a command, its script
// stops the stack's apps instead.
func (j *cutoverJob) pauseDokploy(ctx context.Context, env MigrationEnv, command bool) (int, error) {
	n := 0
	done := map[string]bool{}
	for _, ms := range env.Services {
		if ms.Kind != "app" {
			continue
		}
		n++
		app := dokployApp(ms)
		if done[app] {
			continue
		}
		done[app] = true
		// Before it stops: one that stopped without an answer is started again too.
		j.update(func(co *Cutover) {
			if !slices.Contains(co.Stopped, app) {
				co.Stopped = append(co.Stopped, app)
			}
		})
		if command && strings.HasPrefix(app, "compose:") {
			continue
		}
		if err := j.d.run(ctx, app, "stop"); err != nil {
			return n, fmt.Errorf("could not stop %s on Dokploy: %w", ms.Name, err)
		}
	}
	return n, nil
}

// run starts or stops an application or a stack.
func (c *dokployClient) run(ctx context.Context, app, do string) error {
	kind, id, _ := strings.Cut(app, ":")
	return c.post(ctx, kind+"."+do, map[string]string{kind + "Id": id})
}

// checkKey asks for the project with the key, before anything depends on it.
func (c *dokployClient) checkKey(ctx context.Context, projectID string) error {
	var pr dkProject
	return c.get(ctx, "project.one", url.Values{"projectId": {projectID}}, &pr)
}

// haltLines are the script's lines that stop the apps of an environment, or see that they stopped.
func haltLines(env *MigrationEnv) []string {
	var out []string
	for _, ms := range env.Services {
		if ms.Kind != "app" || ms.Container == "" {
			continue
		}
		app, service, _ := strings.Cut(ms.Container, "/")
		out = append(out, compose.ShellJoin([]string{"halt", ms.Name, app, service}))
	}
	return out
}
