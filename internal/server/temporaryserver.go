package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
)

// Temporary build servers (ADR 0122): when no build server of one's own has a place, one is ordered at
// Hetzner. It joins the installation as any server does. It takes as many builds at once as the settings
// say; when all are full another is ordered, up to the limit an administrator sets. Hetzner charges every
// started hour in full, so the last one stays for other builds until its hour is over; the others go when
// they have nothing to build.

const settingHetzner = "hetzner" // sealed hetznerSettings JSON

type hetznerSettings struct {
	Token      string `json:"token"`
	ServerType string `json:"serverType"`
	Location   string `json:"location"`
	Arch       string `json:"arch"` // of the server type
	// BuildsPerServer is how many builds one server does at once.
	BuildsPerServer int `json:"buildsPerServer"`
	// MaxServers is how many servers are paid for at once at most.
	MaxServers int `json:"maxServers"`
}

// sameServer reports whether both order the same: the limits are no reason for another.
func (h hetznerSettings) sameServer(o hetznerSettings) bool {
	return h.Token == o.Token && h.ServerType == o.ServerType && h.Location == o.Location
}

const (
	defaultBuildsPerServer = 2
	maxBuildsPerServer     = 20
	defaultMaxServers      = 2
	mostMaxServers         = 20
)

var (
	// buildServerWait is how long a new server may take to start, install the agent and connect.
	buildServerWait = 15 * time.Minute
	// buildServerSweep is how often servers left behind are looked for.
	buildServerSweep = 5 * time.Minute
)

const (
	// buildServerHour is what Hetzner charges for at least, and buildServerMargin how long before its end
	// a server goes, so that deleting it does not start the next one.
	buildServerHour   = time.Hour
	buildServerMargin = 3 * time.Minute
)

const buildServerImage = "ubuntu-24.04"

// temporaryServer is one that was ordered. It belongs to the installation and not to the deployment that
// needed it first: when that is cancelled it starts all the same, for the builds that wait and those that
// come.
type temporaryServer struct {
	id       uuid.UUID
	settings hetznerSettings // it was ordered with
	ready    bool            // it has joined
	replaced bool            // an administrator chose another kind since: it gets no more builds
	leaving  bool            // it is being deleted
}

// temporaryServers is what buildServers knows of those ordered at Hetzner, behind the same lock.
type temporaryServers struct {
	temporary map[uuid.UUID]*temporaryServer
	// orders is since when each is paid for: one that is gone counts for the limit until its hour is over.
	orders map[uuid.UUID]time.Time
	failed struct { // the last order that did
		err string
		at  time.Time
	}
}

// ready says whether a server can be built on now: one that was not ordered can. The caller holds the lock.
func (b *buildServers) ready(server uuid.UUID) bool {
	t := b.temporary[server]
	return t == nil || t.ready && !t.leaving && !t.replaced
}

// free is how many more builds fit on a server, places being those of one's own. The caller holds the lock.
func (b *buildServers) free(server uuid.UUID, places int) int {
	if t := b.temporary[server]; t != nil {
		places = t.settings.BuildsPerServer
	}
	return places - len(b.builds[server])
}

// rather says whether a build goes to a and not to c: to one's own first, there to the least busy, and to
// the fullest of the temporary ones, so that the others run out of work and go. The caller holds the lock.
func (b *buildServers) rather(a, c uuid.UUID) bool {
	own := b.temporary[a] == nil
	if own != (b.temporary[c] == nil) {
		return own
	}
	return own == (len(b.builds[a]) < len(b.builds[c])) && len(b.builds[a]) != len(b.builds[c])
}

// short says whether every place that is free on servers, or will be once they have started, is for a build
// older than this one. The caller holds the lock.
func (b *buildServers) short(dep Deployment, servers []uuid.UUID, places int) bool {
	free := 0
	for _, id := range servers {
		free += max(b.free(id, places), 0)
	}
	for _, w := range b.waits {
		if w.before(buildWait{since: dep.CreatedAt}) && slices.ContainsFunc(w.servers, func(id uuid.UUID) bool { return slices.Contains(servers, id) }) {
			free--
		}
	}
	return free <= 0
}

// usable are the temporary servers that builds go to, or will once they have started.
func (b *buildServers) usable() (out []temporaryServer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.temporary {
		if !t.leaving && !t.replaced {
			out = append(out, *t)
		}
	}
	return out
}

// order notes a server that is being ordered, which the deployment waits for; nil when the limit is
// reached. The caller holds the lock.
func (b *buildServers) order(deployment uuid.UUID, settings hetznerSettings) *temporaryServer {
	for id, since := range b.orders {
		if b.temporary[id] == nil && time.Since(since) >= buildServerHour-buildServerMargin {
			delete(b.orders, id)
		}
	}
	if len(b.orders) >= settings.MaxServers {
		return nil
	}
	if b.temporary == nil {
		b.temporary, b.orders = map[uuid.UUID]*temporaryServer{}, map[uuid.UUID]time.Time{}
	}
	t := &temporaryServer{id: ids.New(), settings: settings}
	b.temporary[t.id], b.orders[t.id] = t, time.Now()
	if w, ok := b.waits[deployment]; ok {
		w.servers = append(slices.Clone(w.servers), t.id)
		b.waits[deployment] = w
	}
	return t
}

// settle says how an order ended. One that Hetzner never took costs nothing and does not count.
func (b *buildServers) settle(t *temporaryServer, err error, taken bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		t.ready = true
		return
	}
	b.failed.err, b.failed.at = err.Error(), time.Now()
	delete(b.temporary, t.id)
	if !taken {
		delete(b.orders, t.id)
	}
}

// inUse says whether a server builds, or a build that waits may get a place on it: it is not deleted then.
// The caller holds the lock.
func (b *buildServers) inUse(server uuid.UUID) bool {
	if len(b.builds[server]) > 0 {
		return true
	}
	for _, w := range b.waits {
		if slices.Contains(w.servers, server) {
			return true
		}
	}
	return false
}

// spares takes out the servers with nothing to build that no build waits for, for the caller to delete. One
// stays for more builds until its hour is over, unless another of its kind is there: the one paid for the
// longest.
func (b *buildServers) spares() (out []temporaryServer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var idle []*temporaryServer
	used := false
	for id, t := range b.temporary {
		switch {
		case !t.ready || t.leaving:
		case b.inUse(id):
			used = used || !t.replaced
		default:
			idle = append(idle, t)
		}
	}
	slices.SortFunc(idle, func(a, c *temporaryServer) int { return b.orders[c.id].Compare(b.orders[a.id]) })
	for _, t := range idle {
		if !used && !t.replaced {
			used = true
			continue
		}
		t.leaving = true
		out = append(out, *t)
	}
	return out
}

// retire takes a server out whose hour ends, unless it is in use: another hour begins then, which counts
// for the limit as the first did.
func (b *buildServers) retire(server uuid.UUID) (retired, stays bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.temporary[server]
	if t == nil || t.leaving {
		return false, false
	}
	if b.inUse(server) {
		b.orders[server] = b.orders[server].Add(buildServerHour)
		return false, true
	}
	t.leaving = true
	return true, false
}

// retireAll takes all of them out; false when one is starting or building.
func (b *buildServers) retireAll() (out []uuid.UUID, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.anyInUse() {
		return nil, false
	}
	for id, t := range b.temporary {
		t.leaving = true
		out = append(out, id)
	}
	return out, true
}

// anyInUse says whether one is starting or building. The caller holds the lock.
func (b *buildServers) anyInUse() bool {
	for id, t := range b.temporary {
		if !t.leaving && (!t.ready || len(b.builds[id]) > 0) {
			return true
		}
	}
	return false
}

// forget ends what is known of a server that was taken out.
func (b *buildServers) forget(server uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.temporary, server)
}

// keeps says whether a server, by its label at Hetzner, is one that is not to be deleted.
func (b *buildServers) keeps(label string) bool {
	id, err := uuid.Parse(label)
	if err != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.temporary[id]
	return t != nil && !t.leaving
}

// hetzner returns the stored settings and a client for them, or nil when Hetzner is not connected.
func (s *Server) hetzner(ctx context.Context) (*hetznerClient, hetznerSettings, error) {
	var st hetznerSettings
	ok, err := s.loadSealed(ctx, settingHetzner, &st)
	if err != nil || !ok || st.Token == "" {
		return nil, st, err
	}
	return s.hetznerWith(st.Token), st, nil
}

func (s *Server) hetznerWith(token string) *hetznerClient {
	return &hetznerClient{base: s.cfg.HetznerAPI, token: token, http: s.outbound}
}

// noTemporaryServers says why no temporary server can join this installation, or "" when one can.
func (s *Server) noTemporaryServers() string {
	if s.joinsByCode() {
		return "Servera has no public address here, and has to know a server's address before it can join: make a server of your own a build server instead"
	}
	return ""
}

// archFits says whether a server can run what a processor builds; one not known yet can, as in sameArch.
func archFits(arch string, n Node) bool {
	on := nodeArch(n)
	return arch == "" || on == "" || arch == on
}

// orderFor orders a server at Hetzner when the places on servers, those a deployment may be built on, are
// all taken or for older builds. starting says that it waits for one that is starting, and problem why none
// is ordered although it needs one. An order that failed since the build began to wait is not made again
// for it.
func (s *Server) orderFor(ctx context.Context, dep Deployment, home uuid.UUID, servers []uuid.UUID, began time.Time) (starting bool, problem string, err error) {
	to, ok := s.copyableNode(ctx, home)
	if !ok || to.BuildServer {
		return false, "", nil // away or without a private network, or it builds itself
	}
	for _, t := range s.builders.usable() {
		if n, err := s.store.GetNode(ctx, t.id); t.ready && err == nil {
			if ok, known := s.meshWay(n, to, time.Now()); !ok && known {
				return false, noMesh(n, to), nil // and the next one would not reach it either
			}
		}
	}
	b := &s.builders
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.short(dep, servers, maxConcurrentBuilds) {
		return slices.ContainsFunc(servers, func(id uuid.UUID) bool { return !b.ready(id) }), "", nil
	}
	c, st, err := s.hetzner(ctx) // behind the lock: it is not disconnected meanwhile
	if err != nil || c == nil {
		return false, "", err
	}
	if why := s.noTemporaryServers(); why != "" {
		return false, why, nil
	}
	if !s.hub.hasFeature(home, protocol.FeatureImageNames) {
		return false, olderThanBuildServers, nil
	}
	if !archFits(st.Arch, to) { // an image runs on the processor it was built for (ADR 0089)
		return false, fmt.Sprintf("the build servers at Hetzner are %s and %s is %s: choose another type in Settings → Sources", st.Arch, to.Name, nodeArch(to)), nil
	}
	if b.failed.at.After(began) {
		return false, b.failed.err, nil
	}
	t := b.order(dep.ID, st)
	if t == nil {
		return false, fmt.Sprintf("Servera ordered as many build servers within the hour as it may (%d): deploy again later, or raise that in Settings → Sources", st.MaxServers), nil
	}
	go s.orderBuildServer(c, t)
	return true, "", nil
}

// orderBuildServer orders a server and waits until it has joined. When it does not, nothing of it stays.
func (s *Server) orderBuildServer(c *hetznerClient, t *temporaryServer) {
	ctx, cancel := context.WithTimeout(context.Background(), buildServerWait)
	defer cancel()
	start := time.Now()
	taken, err := s.startBuildServer(ctx, c, t)
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("the build server at Hetzner did not connect within %d minutes: it has to reach %s", int(buildServerWait.Minutes()), s.publicURL())
	}
	s.builders.settle(t, err, taken)
	if err != nil {
		s.log.Error("order a build server", "node", t.id, "err", err)
		s.removeBuildServer(*t)
		return
	}
	s.log.Info("a build server is ready", "node", t.id, "took", time.Since(start).Round(time.Second))
	time.AfterFunc(time.Until(start.Add(buildServerHour-buildServerMargin)), func() { s.endBuildServerHour(*t) })
	s.dropSpares() // the builds it was for may be cancelled
}

// startBuildServer returns when the server has joined. taken says whether Hetzner may have made one.
func (s *Server) startBuildServer(ctx context.Context, c *hetznerClient, t *temporaryServer) (taken bool, err error) {
	install, err := s.store.InstallationID(ctx)
	if err != nil {
		return false, err
	}
	types, err := c.serverTypes(ctx)
	if err != nil {
		return false, err
	}
	if _, why := pickServerType(types, t.settings.ServerType, t.settings.Location); why != "" {
		return false, errors.New("Hetzner: " + why)
	}
	key, err := c.lockedKey(ctx, install.String())
	if err != nil {
		return false, err
	}
	name := "servera-build-" + compactID(t.id)
	token, hash := newToken("srvnode_")
	made, err := s.store.CreateTemporaryNode(ctx, t.id, name, hash)
	if err != nil {
		return false, err
	}
	if err := c.createServer(ctx, hetznerCreate{
		Name: name, ServerType: t.settings.ServerType, Location: t.settings.Location, Image: buildServerImage, SSHKeys: []int64{key},
		UserData: buildServerScript(s.joinCommand(made, token)),
		Labels:   map[string]string{labelInstallation: install.String(), labelBuildNode: t.id.String()},
	}); err != nil {
		var he hetznerError
		refused := errors.As(err, &he) && he.status >= 400 && he.status < 500
		return !refused, err
	}
	for {
		if _, ok := s.copyableNode(ctx, t.id); ok {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(buildServerPoll):
		}
	}
}

// releaseBuildServer ends a deployment's build on a server, and has the servers deleted that are not needed
// any more.
func (s *Server) releaseBuildServer(server, deployment uuid.UUID) {
	s.builders.release(server, deployment)
	s.dropSpares()
}

func (s *Server) dropSpares() {
	for _, t := range s.builders.spares() {
		go s.removeBuildServer(t)
	}
}

// endBuildServerHour deletes a server whose paid hour is about to end, or looks again an hour later when it
// is in use.
// ponytail: images of earlier builds stay on it meanwhile; clean them up if one ever lives for days.
func (s *Server) endBuildServerHour(t temporaryServer) {
	switch retired, stays := s.builders.retire(t.id); {
	case retired:
		s.removeBuildServer(t)
	case stays:
		time.AfterFunc(buildServerHour, func() { s.endBuildServerHour(t) })
	}
}

// buildServerScript is what a new server runs when it starts. Hetzner gives this script, with the node
// token in it, to anything on the server that asks its metadata address, and a build runs other
// people's code: that address leads nowhere before anything else happens.
func buildServerScript(join string) string {
	return "#!/bin/bash\nset -e\nexport HOME=/root\nip route add blackhole 169.254.169.254/32\n" + join + " --yes\n"
}

// removeBuildServer deletes a server that was taken out and forgets its node. What cannot be deleted now is
// found again by sweepBuildServers.
func (s *Server) removeBuildServer(t temporaryServer) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	defer s.builders.forget(t.id)
	c := s.hetznerWith(t.settings.Token)
	install, err := s.store.InstallationID(ctx)
	if err == nil {
		// By its label and not by an id: an order whose answer was lost may have made a server too.
		var servers []hetznerServer
		servers, err = c.buildServers(ctx, install.String())
		for _, sv := range servers {
			if sv.Labels[labelBuildNode] == t.id.String() {
				err = errors.Join(err, c.deleteServer(ctx, sv.ID))
			}
		}
	}
	if err != nil {
		s.log.Error("delete a build server; trying again in a few minutes", "node", t.id, "err", err)
	}
	s.forgetBuildNode(ctx, t.id)
}

func (s *Server) forgetBuildNode(ctx context.Context, node uuid.UUID) {
	if err := s.store.DeleteNode(ctx, node); err != nil {
		s.log.Error("forget a build server", "node", node, "err", err)
	}
	s.hub.Disconnect(node, "its hour is over")
	s.hub.PushAll(ctx) // it leaves the private network
}

// runBuildServerSweep deletes what a control plane that stopped halfway, or a failed call, left behind:
// a forgotten server costs money until someone notices.
func (s *Server) runBuildServerSweep(ctx context.Context) {
	t := time.NewTicker(buildServerSweep)
	defer t.Stop()
	for {
		if err := s.sweepBuildServers(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("look for build servers left behind", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) sweepBuildServers(ctx context.Context) error {
	nodes, err := s.store.ListTemporaryNodes(ctx)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if !s.builders.keeps(n.ID.String()) {
			s.forgetBuildNode(ctx, n.ID)
		}
	}
	c, _, err := s.hetzner(ctx)
	if err != nil || c == nil {
		return err
	}
	install, err := s.store.InstallationID(ctx)
	if err != nil {
		return err
	}
	servers, err := c.buildServers(ctx, install.String())
	for _, sv := range servers {
		if s.builders.keeps(sv.Labels[labelBuildNode]) {
			continue
		}
		if derr := c.deleteServer(ctx, sv.ID); derr != nil {
			err = errors.Join(err, derr)
			continue
		}
		s.log.Info("deleted a build server left behind", "server", sv.ID)
	}
	return err
}

// pickServerType finds a type and says why it cannot be had in a location.
func pickServerType(types []HetznerServerType, name, location string) (HetznerServerType, string) {
	for _, t := range types {
		if t.Name != name {
			continue
		}
		for _, l := range t.Locations {
			if l.Name == location {
				return t, ""
			}
		}
		return t, fmt.Sprintf("%s is not available in %s right now", name, location)
	}
	return HetznerServerType{}, fmt.Sprintf("the server type %s is not offered any more, or not right now", name)
}

// suggestServerType is the cheapest type with room for a build, for the processor arch.
func suggestServerType(types []HetznerServerType, arch string) (name, location string) {
	for _, t := range types { // the cheapest first
		if t.Cores >= 4 && t.MemoryGB >= 8 && (arch == "" || t.Arch == arch) {
			return t.Name, t.Locations[0].Name
		}
	}
	return "", ""
}

// ---- Settings → Sources -------------------------------------------------------------------------

type hetznerStatus struct {
	Connected  bool   `json:"connected"`
	ServerType string `json:"serverType"`
	Location   string `json:"location"`
	// BuildsPerServer is how many builds one server does at once; for more, another is ordered.
	BuildsPerServer int `json:"buildsPerServer"`
	// MaxServers is how many servers are ordered within an hour at most.
	MaxServers int    `json:"maxServers"`
	Error      string `json:"error,omitempty"`
	// ServerTypes are what can be chosen now, the cheapest first.
	ServerTypes []HetznerServerType `json:"serverTypes" nullable:"false"`
}

type putHetznerRequest struct {
	Token      string `json:"token,omitempty" description:"A read and write API token of a Hetzner Cloud project. Left out, the stored one stays."`
	ServerType string `json:"serverType,omitempty" description:"Left out with a new connection, a type that suits this installation is chosen."`
	Location   string `json:"location,omitempty"`
	// BuildsPerServer left out stays as it is.
	BuildsPerServer int `json:"buildsPerServer,omitempty" description:"How many builds one server does at once, 1 to 20; 2 at first. When all servers are full, another is ordered."`
	// MaxServers left out stays as it is.
	MaxServers int `json:"maxServers,omitempty" description:"How many servers may be paid for in the same hour, 1 to 20; 2 at first. Builds beyond it wait."`
}

// GET /settings/hetzner
func (s *Server) getHetzner(w http.ResponseWriter, r *http.Request) {
	c, st, err := s.hetzner(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	out := hetznerStatus{Connected: c != nil, ServerType: st.ServerType, Location: st.Location, BuildsPerServer: st.BuildsPerServer, MaxServers: st.MaxServers, ServerTypes: []HetznerServerType{}}
	if c != nil {
		if types, err := c.serverTypes(r.Context()); err != nil {
			out.Error = err.Error()
		} else {
			out.ServerTypes = types
			if _, why := pickServerType(types, st.ServerType, st.Location); why != "" {
				out.Error = why
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

const buildServersInUse = "a build server is starting or in use: try again when its build has ended"

// PUT /settings/hetzner: saved only when the token works and may write.
func (s *Server) putHetzner(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in putHetznerRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	if why := s.noTemporaryServers(); why != "" {
		writeError(w, http.StatusConflict, why)
		return
	}
	_, st, err := s.hetzner(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	next := st
	next.Token = firstNonEmpty(strings.TrimSpace(in.Token), st.Token)
	if next.Token == "" {
		writeError(w, http.StatusBadRequest, "paste a Hetzner Cloud API token")
		return
	}
	next.BuildsPerServer = cmp.Or(in.BuildsPerServer, st.BuildsPerServer, defaultBuildsPerServer)
	if next.BuildsPerServer < 1 || next.BuildsPerServer > maxBuildsPerServer {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("a server does between 1 and %d builds at once", maxBuildsPerServer))
		return
	}
	next.MaxServers = cmp.Or(in.MaxServers, st.MaxServers, defaultMaxServers)
	if next.MaxServers < 1 || next.MaxServers > mostMaxServers {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("the most servers in an hour is a number between 1 and %d", mostMaxServers))
		return
	}
	c := s.hetznerWith(next.Token)
	types, err := c.serverTypes(ctx)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Hetzner did not accept the token: "+strings.TrimPrefix(err.Error(), "Hetzner: "))
		return
	}
	next.ServerType, next.Location = firstNonEmpty(in.ServerType, st.ServerType), firstNonEmpty(in.Location, st.Location)
	if next.ServerType == "" {
		arch := ""
		if id, ok := s.controlPlaneNode(ctx); ok {
			if n, err := s.store.GetNode(ctx, id); err == nil {
				arch = nodeArch(n)
			}
		}
		next.ServerType, next.Location = suggestServerType(types, arch)
	}
	kind, why := pickServerType(types, next.ServerType, next.Location)
	if why != "" {
		writeError(w, http.StatusBadRequest, why)
		return
	}
	next.Arch = kind.Arch
	install, err := s.store.InstallationID(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The key is needed for every build, and making it shows that the token may write.
	if _, err := c.lockedKey(ctx, install.String()); err != nil {
		writeError(w, http.StatusBadRequest, "the token cannot make servers; give it Read & Write: "+strings.TrimPrefix(err.Error(), "Hetzner: "))
		return
	}
	if next.Token != st.Token && st.Token != "" {
		var he hetznerError
		// A token Hetzner no longer accepts deletes nothing, now or later: a new one of the same project does.
		if err := s.lastSweep(ctx); err != nil && !(errors.As(err, &he) && he.status == http.StatusUnauthorized) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
	}
	s.builders.mu.Lock()
	defer s.builders.mu.Unlock()
	if next.Token != st.Token && s.builders.anyInUse() { // one that began just now
		writeError(w, http.StatusConflict, buildServersInUse)
		return
	}
	if err := s.saveSealed(ctx, settingHetzner, next); err != nil {
		s.fail(w, err)
		return
	}
	for _, t := range s.builders.temporary {
		t.replaced, t.settings.BuildsPerServer = !t.settings.sameServer(next), next.BuildsPerServer
	}
	defer func() { go s.dropSpares() }() // not behind the lock
	s.audit(r, nil, "settings.hetzner.save", "settings", nil, map[string]any{"serverType": next.ServerType, "location": next.Location, "buildsPerServer": next.BuildsPerServer, "maxServers": next.MaxServers})
	writeJSON(w, http.StatusOK, hetznerStatus{Connected: true, ServerType: next.ServerType, Location: next.Location, BuildsPerServer: next.BuildsPerServer, MaxServers: next.MaxServers, ServerTypes: types})
}

// lastSweep deletes every temporary server while the token for them is still known. An error says that one
// is building, or that they may still be there: without the token Servera could never delete them.
func (s *Server) lastSweep(ctx context.Context) error {
	retired, ok := s.builders.retireAll()
	if !ok {
		return errors.New(buildServersInUse)
	}
	err := s.sweepBuildServers(ctx)
	for _, id := range retired {
		s.builders.forget(id)
	}
	if err != nil {
		return fmt.Errorf("the build servers at Hetzner could not be deleted, and without the token Servera cannot delete them later: %w", err)
	}
	return nil
}

type deleteHetznerRequest struct {
	Force bool `query:"force" json:"-" description:"Disconnect although build servers may be left at Hetzner. They cost money until someone deletes them there; their names begin with servera-build-."`
}

// DELETE /settings/hetzner
func (s *Server) deleteHetzner(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "true"
	if err := s.lastSweep(r.Context()); err != nil && (!force || err.Error() == buildServersInUse) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.builders.mu.Lock()
	defer s.builders.mu.Unlock()
	if s.builders.anyInUse() { // one that began just now
		writeError(w, http.StatusConflict, buildServersInUse)
		return
	}
	if _, err := s.store.db.Exec(r.Context(), `DELETE FROM settings WHERE key=$1`, settingHetzner); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, nil, "settings.hetzner.delete", "settings", nil, map[string]any{"forced": force})
	w.WriteHeader(http.StatusNoContent)
}
