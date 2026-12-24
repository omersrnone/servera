package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeHetzner is a project at Hetzner with the parts of its API that Servera uses.
type fakeHetzner struct {
	mu       sync.Mutex
	nextID   int64
	servers  map[int64]map[string]string // labels by id
	created  []hetznerCreate
	keys     int
	refuse   string // the code creating a server fails with
	keep     bool   // deleting a server fails
	revoked  bool   // the token is not accepted any more
	onCreate func(hetznerCreate)
}

const fakeHetznerToken = "good"

func newFakeHetzner(t *testing.T) (*fakeHetzner, string) {
	f := &fakeHetzner{servers: map[int64]map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func (f *fakeHetzner) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeHetzner) labels() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []map[string]string{}
	for _, l := range f.servers {
		out = append(out, l)
	}
	return out
}

func (f *fakeHetzner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func(status int, code, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	}
	if r.Header.Get("Authorization") != "Bearer "+fakeHetznerToken || f.revoked {
		fail(http.StatusUnauthorized, "unauthorized", "unable to authenticate")
		return
	}
	matches := func(labels map[string]string) bool {
		for _, want := range strings.Split(r.URL.Query().Get("label_selector"), ",") {
			k, v, valued := strings.Cut(want, "=")
			if got, ok := labels[k]; !ok || valued && got != v {
				return false
			}
		}
		return true
	}
	switch {
	case r.URL.Path == "/server_types" && r.URL.Query().Get("page") == "1":
		fmt.Fprint(w, `{"server_types":[
			{"name":"big","architecture":"x86","cores":8,"memory":16,"disk":160,"prices":[{"location":"fsn1","price_hourly":{"net":"0.0250"}}],"locations":[{"name":"fsn1","available":true,"deprecation":null}]},
			{"name":"tiny","architecture":"x86","cores":2,"memory":2,"disk":40,"prices":[{"location":"fsn1","price_hourly":{"net":"0.0050"}}],"locations":[{"name":"fsn1","available":true,"deprecation":null}]},
			{"name":"gone","architecture":"x86","cores":4,"memory":8,"disk":80,"prices":[{"location":"fsn1","price_hourly":{"net":"0.0010"}}],"locations":[{"name":"fsn1","available":true,"deprecation":{"announced":"2026-01-01T00:00:00Z","unavailable_after":"2026-04-01T00:00:00Z"}}]}
		],"meta":{"pagination":{"next_page":2}}}`)
	case r.URL.Path == "/server_types":
		fmt.Fprint(w, `{"server_types":[
			{"name":"mid","architecture":"x86","cores":4,"memory":8,"disk":80,"prices":[{"location":"fsn1","price_hourly":{"net":"0.0120"}},{"location":"hel1","price_hourly":{"net":"0.0100"}},{"location":"ash","price_hourly":{"net":"0.0090"}}],
				"locations":[{"name":"fsn1","available":true,"deprecation":null},{"name":"hel1","available":true,"deprecation":null},{"name":"ash","available":false,"deprecation":null}]},
			{"name":"arm","architecture":"arm","cores":4,"memory":8,"disk":80,"prices":[{"location":"fsn1","price_hourly":{"net":"0.0110"}}],"locations":[{"name":"fsn1","available":true,"deprecation":null}]}
		],"meta":{"pagination":{"next_page":null}}}`)
	case r.URL.Path == "/ssh_keys" && r.Method == http.MethodGet:
		if f.keys == 0 {
			fmt.Fprint(w, `{"ssh_keys":[]}`)
			return
		}
		fmt.Fprint(w, `{"ssh_keys":[{"id":7}]}`)
	case r.URL.Path == "/ssh_keys":
		f.keys++
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"ssh_key":{"id":7}}`)
	case r.URL.Path == "/servers" && r.Method == http.MethodGet:
		list := []hetznerServer{}
		for id, labels := range f.servers {
			if matches(labels) {
				list = append(list, hetznerServer{ID: id, Labels: labels})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"servers": list, "meta": map[string]any{"pagination": map[string]any{"next_page": nil}}})
	case r.URL.Path == "/servers":
		if f.refuse != "" {
			fail(http.StatusForbidden, f.refuse, "server limit reached")
			return
		}
		var in hetznerCreate
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.nextID++
		f.servers[f.nextID] = in.Labels
		f.created = append(f.created, in)
		if f.onCreate != nil {
			go f.onCreate(in)
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"server":{"id":%d}}`, f.nextID)
	case strings.HasPrefix(r.URL.Path, "/servers/") && r.Method == http.MethodDelete:
		var id int64
		_, _ = fmt.Sscanf(r.URL.Path, "/servers/%d", &id)
		if _, ok := f.servers[id]; !ok {
			fail(http.StatusNotFound, "not_found", "server not found")
			return
		}
		if f.keep {
			fail(http.StatusServiceUnavailable, "unavailable", "try again later")
			return
		}
		delete(f.servers, id)
		fmt.Fprint(w, `{"action":{}}`)
	default:
		fail(http.StatusNotFound, "not_found", r.Method+" "+r.URL.Path)
	}
}

func TestHetznerServerTypes(t *testing.T) {
	_, url := newFakeHetzner(t)
	c := &hetznerClient{base: url, token: fakeHetznerToken, http: http.DefaultClient}
	types, err := c.serverTypes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ty := range types {
		for _, l := range ty.Locations {
			got = append(got, ty.Name+"@"+l.Name)
		}
	}
	// Too small, being withdrawn and sold out are left out; the cheapest comes first.
	if want := "mid@hel1 mid@fsn1 arm@fsn1 big@fsn1"; strings.Join(got, " ") != want {
		t.Errorf("server types: %v, want %s", got, want)
	}
	for arch, want := range map[string]string{"amd64": "mid hel1", "arm64": "arm fsn1", "": "mid hel1", "riscv64": " "} {
		if name, loc := suggestServerType(types, arch); name+" "+loc != want {
			t.Errorf("suggested for %q: %s in %s, want %s", arch, name, loc, want)
		}
	}
	if _, why := pickServerType(types, "mid", "ash"); !strings.Contains(why, "not available in ash") {
		t.Errorf("sold out: %q", why)
	}

	c.token = "bad"
	if _, err := c.serverTypes(t.Context()); err == nil || err.Error() != "Hetzner: unable to authenticate" {
		t.Errorf("a bad token: %v", err)
	}
}

func TestHetznerDeleteServerTwice(t *testing.T) {
	f, url := newFakeHetzner(t)
	f.servers[4] = map[string]string{}
	c := &hetznerClient{base: url, token: fakeHetznerToken, http: http.DefaultClient}
	for range 2 {
		if err := c.deleteServer(t.Context(), 4); err != nil {
			t.Fatal(err)
		}
	}
}

// The metadata address, which gives the node token to whoever asks, is closed before anything else.
func TestBuildServerScript(t *testing.T) {
	script := buildServerScript("sudo bash install.sh --node-token secret")
	if closed, token := strings.Index(script, "blackhole 169.254.169.254"), strings.Index(script, "secret"); closed < 0 || closed > token {
		t.Errorf("script:\n%s", script)
	}
	if !strings.HasPrefix(script, "#!/bin/bash\n") || !strings.HasSuffix(script, " --yes\n") {
		t.Errorf("script:\n%s", script)
	}
}
