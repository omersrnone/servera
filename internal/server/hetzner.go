package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// The part of Hetzner's Cloud API that temporary build servers need (ADR 0122).

type hetznerClient struct {
	base  string
	token string
	http  *http.Client
}

// hetznerError is a failure reported by (or on the way to) Hetzner.
type hetznerError struct {
	code, msg string
	status    int // the answer's; 0 when none came
}

func (e hetznerError) Error() string { return "Hetzner: " + e.msg }

func (c *hetznerClient) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the address asked for says nothing to a person
		}
		return hetznerError{msg: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return hetznerError{msg: err.Error(), status: resp.StatusCode}
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return hetznerError{code: e.Error.Code, msg: firstNonEmpty(e.Error.Message, resp.Status), status: resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type hetznerMeta struct {
	Pagination struct {
		NextPage *int `json:"next_page"`
	} `json:"pagination"`
}

// HetznerServerType is a kind of server a build can run on, and where it can be had now.
type HetznerServerType struct {
	Name      string            `json:"name"`
	Arch      string            `json:"arch" enum:"amd64,arm64"`
	Cores     int               `json:"cores"`
	MemoryGB  float64           `json:"memoryGB"`
	DiskGB    int               `json:"diskGB"`
	Locations []HetznerLocation `json:"locations" nullable:"false"`
}

type HetznerLocation struct {
	Name string `json:"name"`
	// PriceHourly is in the account's currency, without VAT.
	PriceHourly string `json:"priceHourly"`
}

// buildMemoryGB is the least memory a build server has: with less, builds run out of it.
const buildMemoryGB = 4

// serverTypes lists what a build can run on, the cheapest first.
func (c *hetznerClient) serverTypes(ctx context.Context) ([]HetznerServerType, error) {
	out := []HetznerServerType{}
	for page := 1; ; {
		var res struct {
			ServerTypes []struct {
				Name         string  `json:"name"`
				Architecture string  `json:"architecture"`
				Cores        int     `json:"cores"`
				Memory       float64 `json:"memory"`
				Disk         int     `json:"disk"`
				Prices       []struct {
					Location    string `json:"location"`
					PriceHourly struct {
						Net string `json:"net"`
					} `json:"price_hourly"`
				} `json:"prices"`
				Locations []struct {
					Name        string          `json:"name"`
					Available   bool            `json:"available"`
					Deprecation json.RawMessage `json:"deprecation"`
				} `json:"locations"`
			} `json:"server_types"`
			Meta hetznerMeta `json:"meta"`
		}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/server_types?per_page=50&page=%d", page), nil, &res); err != nil {
			return nil, err
		}
		for _, t := range res.ServerTypes {
			arch := map[string]string{"x86": "amd64", "arm": "arm64"}[t.Architecture]
			if arch == "" || t.Memory < buildMemoryGB {
				continue
			}
			st := HetznerServerType{Name: t.Name, Arch: arch, Cores: t.Cores, MemoryGB: t.Memory, DiskGB: t.Disk}
			for _, l := range t.Locations {
				if !l.Available || len(l.Deprecation) > 0 && string(l.Deprecation) != "null" {
					continue
				}
				for _, p := range t.Prices {
					if p.Location == l.Name {
						st.Locations = append(st.Locations, HetznerLocation{Name: l.Name, PriceHourly: p.PriceHourly.Net})
					}
				}
			}
			if len(st.Locations) > 0 {
				slices.SortStableFunc(st.Locations, func(a, b HetznerLocation) int { return cmp.Compare(a.price(), b.price()) })
				out = append(out, st)
			}
		}
		if res.Meta.Pagination.NextPage == nil {
			break
		}
		page = *res.Meta.Pagination.NextPage
	}
	slices.SortStableFunc(out, func(a, b HetznerServerType) int { return cmp.Compare(a.Locations[0].price(), b.Locations[0].price()) })
	return out, nil
}

func (l HetznerLocation) price() float64 {
	p, _ := strconv.ParseFloat(l.PriceHourly, 64)
	return p
}

// The labels that say which installation and which node a server at Hetzner belongs to. Only servers
// with this installation's label are ever deleted.
const (
	labelInstallation = "servera-installation"
	labelBuildNode    = "servera-build-node"
)

type hetznerServer struct {
	ID     int64             `json:"id"`
	Labels map[string]string `json:"labels"`
}

// buildServers are the servers ordered for builds of one installation.
func (c *hetznerClient) buildServers(ctx context.Context, installation string) ([]hetznerServer, error) {
	var out []hetznerServer
	for page := 1; ; {
		var res struct {
			Servers []hetznerServer `json:"servers"`
			Meta    hetznerMeta     `json:"meta"`
		}
		selector := url.QueryEscape(labelInstallation + "=" + installation + "," + labelBuildNode)
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/servers?per_page=50&page=%d&label_selector=%s", page, selector), nil, &res); err != nil {
			return nil, err
		}
		for _, sv := range res.Servers {
			// Asked for again here: what is deleted must not hang on the filter alone.
			if sv.Labels[labelInstallation] == installation && sv.Labels[labelBuildNode] != "" {
				out = append(out, sv)
			}
		}
		if res.Meta.Pagination.NextPage == nil {
			return out, nil
		}
		page = *res.Meta.Pagination.NextPage
	}
}

func (c *hetznerClient) deleteServer(ctx context.Context, id int64) error {
	err := c.do(ctx, http.MethodDelete, fmt.Sprintf("/servers/%d", id), nil, nil)
	var he hetznerError
	if errors.As(err, &he) && he.status == http.StatusNotFound {
		return nil
	}
	return err
}

type hetznerCreate struct {
	Name       string            `json:"name"`
	ServerType string            `json:"server_type"`
	Location   string            `json:"location"`
	Image      string            `json:"image"`
	SSHKeys    []int64           `json:"ssh_keys"`
	UserData   string            `json:"user_data"`
	Labels     map[string]string `json:"labels"`
}

func (c *hetznerClient) createServer(ctx context.Context, in hetznerCreate) error {
	return c.do(ctx, http.MethodPost, "/servers", in, nil)
}

// lockedKey is an SSH key nobody can sign in with: its private half is thrown away here. A server made
// without a key gets a root password instead, which the internet could try.
func (c *hetznerClient) lockedKey(ctx context.Context, installation string) (int64, error) {
	type key struct {
		ID int64 `json:"id"`
	}
	var have struct {
		Keys []key `json:"ssh_keys"`
	}
	if err := c.do(ctx, http.MethodGet, "/ssh_keys?label_selector="+url.QueryEscape(labelInstallation+"="+installation), nil, &have); err != nil {
		return 0, err
	}
	if len(have.Keys) > 0 {
		return have.Keys[0].ID, nil
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		return 0, err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return 0, err
	}
	var made struct {
		Key key `json:"ssh_key"`
	}
	err = c.do(ctx, http.MethodPost, "/ssh_keys", map[string]any{
		"name":       "servera-build-servers-" + installation,
		"public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))),
		"labels":     map[string]string{labelInstallation: installation},
	}, &made)
	return made.Key.ID, err
}
