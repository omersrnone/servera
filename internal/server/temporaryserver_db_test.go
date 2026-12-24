package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/ids"
	"github.com/servera-build/servera/internal/protocol"
)

type temporaryFixture struct {
	*buildServerFixture
	hetzner *fakeHetzner
	install string
}

func newTemporaryFixture(t *testing.T) *temporaryFixture {
	t.Helper()
	f := &temporaryFixture{buildServerFixture: newBuildServerFixture(t)}
	var url string
	f.hetzner, url = newFakeHetzner(t)
	f.s.cfg.HetznerAPI, f.s.outbound = url, http.DefaultClient
	wait := buildServerWait
	buildServerWait = 5 * time.Second
	t.Cleanup(func() { buildServerWait = wait })
	install, err := f.store.InstallationID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.install = install.String()
	f.settings(t, 3)
	f.hetzner.onCreate = func(in hetznerCreate) { f.joinTemporary(t, uuid.MustParse(in.Labels[labelBuildNode])) }
	return f
}

func (f *temporaryFixture) settings(t *testing.T, maxServers int) {
	t.Helper()
	if err := f.s.saveSealed(t.Context(), settingHetzner, hetznerSettings{Token: fakeHetznerToken, ServerType: "mid", Location: "hel1", Arch: "amd64", BuildsPerServer: 2, MaxServers: maxServers}); err != nil {
		t.Fatal(err)
	}
}

func (f *temporaryFixture) joinTemporary(t *testing.T, id uuid.UUID) {
	f.join(t, id, "hetzner")
	f.s.hub.mu.Lock()
	f.s.hub.agents[id].temporary = true
	f.s.hub.mu.Unlock()
}

// request is one of an administrator.
func (f *temporaryFixture) request(t *testing.T, method, target, body string) *http.Request {
	person := context.WithValue(t.Context(), userKey, &Principal{UserID: f.owner(t), Kind: "session"})
	return httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(person)
}

func (f *temporaryFixture) owner(t *testing.T) (id uuid.UUID) {
	t.Helper()
	f.one(t, &id, `SELECT id FROM users LIMIT 1`)
	return id
}

func (f *temporaryFixture) ordered() int {
	f.hetzner.mu.Lock()
	defer f.hetzner.mu.Unlock()
	return len(f.hetzner.created)
}

// gone fails the test unless every temporary server is.
func (f *temporaryFixture) gone(t *testing.T) {
	t.Helper()
	soon(t, "every temporary server is gone", func() bool {
		nodes, err := f.store.ListTemporaryNodes(t.Context())
		f.s.builders.mu.Lock()
		defer f.s.builders.mu.Unlock()
		return err == nil && len(nodes)+len(f.hetzner.labels())+len(f.s.builders.temporary) == 0
	})
}

// endHour lets the paid hour of every temporary server end.
func (f *temporaryFixture) endHour() {
	for _, tmp := range f.s.builders.usable() {
		f.s.endBuildServerHour(tmp)
	}
}

// deploys are deployments of services of their own, the oldest first: a newer one of the same would end the
// older.
func (f *temporaryFixture) deploys(t *testing.T, n int) (deps []Deployment) {
	t.Helper()
	for range n {
		sv, err := f.store.CreateService(t.Context(), NewService{ProjectID: f.project.ID, Name: "api-" + ids.New().String(), Kind: "app"})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.SetInstanceNode(t.Context(), sv.ID, f.env.ID, f.home); err != nil {
			t.Fatal(err)
		}
		f.app = sv
		deps = append(deps, f.deploy(t))
	}
	return deps
}

func (f *temporaryFixture) isLive(t *testing.T, dep Deployment) {
	t.Helper()
	if dep := f.now(t, dep); dep.Status != StatusActive {
		t.Errorf("it is %s: %s", dep.Status, dep.StatusDetail)
	}
}

func (f *temporaryFixture) building() int { return strings.Count(f.said(), "hetzner build") }

func (f *temporaryFixture) orders() int {
	f.s.builders.mu.Lock()
	defer f.s.builders.mu.Unlock()
	return len(f.s.builders.orders)
}

func TestTemporaryBuildServer(t *testing.T) {
	f := newTemporaryFixture(t)
	dep := f.run(t, f.deploy(t))
	f.isLive(t, dep)
	if asked := f.said(); !strings.HasPrefix(asked, "hetzner build, ") || strings.Contains(asked, "home build") ||
		!strings.Contains(asked, "hetzner image_send") || !strings.Contains(asked, "home image_receive") {
		t.Errorf("asked: %s", asked)
	}
	if log := f.log(t, dep); !strings.Contains(log, waitingForHetzner+"\nBuilding on servera-build-") {
		t.Errorf("log:\n%s", log)
	}
	in := f.hetzner.created[0]
	if in.ServerType != "mid" || in.Location != "hel1" || len(in.SSHKeys) != 1 || !strings.Contains(in.UserData, "--node-token srvnode_") {
		t.Errorf("ordered: %+v", in)
	}
	// The hour is paid for: the next build finds the server, and it goes when the hour ends.
	f.isLive(t, f.run(t, f.deploy(t)))
	if f.ordered() != 1 {
		t.Errorf("a second build: %d servers ordered", f.ordered())
	}
	f.endHour()
	f.gone(t)
	if holders, err := f.store.ImageHolders(t.Context(), dep.ID); err != nil || len(holders) != 1 || holders[0] != f.home {
		t.Errorf("the image is on %v (%v), want the service's server %s", holders, err, f.home)
	}
}

// Nothing is ordered while a build server of one's own has a place.
func TestOwnBuildServerComesFirst(t *testing.T) {
	f := newTemporaryFixture(t)
	own := f.builder(t, "own")
	f.isLive(t, f.run(t, f.deploy(t)))
	if f.ordered() != 0 {
		t.Errorf("%d servers ordered, want none", f.ordered())
	}
	for range maxConcurrentBuilds {
		if _, ok := f.s.builders.take(Deployment{ID: ids.New()}, []uuid.UUID{own}, maxConcurrentBuilds); !ok {
			t.Fatal("no place")
		}
	}
	f.isLive(t, f.run(t, f.deploy(t)))
	if f.ordered() != 1 {
		t.Errorf("with a full one: %d servers ordered, want 1", f.ordered())
	}
	for id := range f.s.builders.on(own) {
		f.s.builders.release(own, id)
	}
	f.set(func() { f.asked = nil })
	f.isLive(t, f.run(t, f.deploy(t)))
	if !strings.HasPrefix(f.said(), "own build") {
		t.Errorf("with a place on each: %s", f.said())
	}
	// One that is away is not waited for when one can be ordered.
	f.endHour()
	f.gone(t)
	f.away(own)
	f.isLive(t, f.run(t, f.deploy(t)))
	if f.ordered() != 2 {
		t.Errorf("while one's own is away: %d ordered", f.ordered())
	}
}

func TestTemporaryServerGoesWhatever(t *testing.T) {
	f := newTemporaryFixture(t)
	fails := func(what, why string) {
		t.Helper()
		if dep := f.run(t, f.deploy(t)); dep.Status != StatusFailed || !strings.Contains(dep.StatusDetail, why) {
			t.Errorf("%s: %s, %s", what, dep.Status, dep.StatusDetail)
		}
	}
	f.set(func() { f.failed = errors.New("exit code 1") })
	fails("a failed build", "exit code 1")
	f.set(func() { f.failed = errors.New("write /x: no space left on device") })
	fails("a full disk", "the build server at Hetzner has no disk space left")
	f.endHour() // it waited for the next try
	f.gone(t)

	f.hetzner.set(func() { f.hetzner.refuse = "resource_limit_exceeded" })
	fails("no server to be had", "Hetzner: server limit reached")
	f.gone(t)
	if n := f.orders(); n != 1 {
		t.Errorf("%d orders count, want 1: one that Hetzner refused costs nothing", n)
	}

	f.hetzner.set(func() { f.hetzner.refuse, f.hetzner.onCreate = "", nil })
	buildServerWait = 300 * time.Millisecond
	fails("a server that never connects", "did not connect")
	f.gone(t)
	if n := f.orders(); n != 2 {
		t.Errorf("%d orders count, want 2: one that did not connect was paid for", n)
	}
	f.exec(t, `DELETE FROM settings WHERE key=$1`, settingHetzner)
	fails("without a token", "there is no build server")
}

// What an order could not change is said before there is one.
func TestNothingIsOrderedInVain(t *testing.T) {
	f := newTemporaryFixture(t)
	says := func(why string) {
		t.Helper()
		if dep := f.run(t, f.deploy(t)); !strings.HasPrefix(dep.StatusDetail, why) || f.ordered() != 0 {
			t.Errorf("%d ordered; it says %q, want %q", f.ordered(), dep.StatusDetail, why)
		}
	}
	f.exec(t, `UPDATE nodes SET capacity='{"arch":"arm64"}' WHERE id=$1`, f.home)
	says("the build servers at Hetzner are amd64 and home is arm64")
	f.exec(t, `UPDATE nodes SET capacity='{"arch":"amd64"}' WHERE id=$1`, f.home)
	f.lacks(f.home, protocol.FeatureImageNames)
	says("this server's agent is older than build servers")
	f.s.doorNow.Store(&doorSetting{Kind: doorNone})
	says("Servera has no public address here")
}

// Two builds share a server, a third gets one of its own. One of the two goes as soon as neither builds, and
// the other stays until its hour is over.
func TestTemporaryServersFillUp(t *testing.T) {
	f := newTemporaryFixture(t)
	f.hold = make(chan struct{})
	deps := f.deploys(t, 3)
	var done []chan struct{}
	for _, dep := range deps {
		done = append(done, f.begin(t, dep))
	}
	soon(t, "three builds", func() bool { return f.building() == 3 })
	if n := len(f.hetzner.labels()); n != 2 {
		t.Errorf("three builds on %d servers, want 2", n)
	}
	close(f.hold)
	for i := range done {
		<-done[i]
		f.isLive(t, deps[i])
	}
	soon(t, "one server waits for more builds", func() bool { return len(f.hetzner.labels()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if len(f.hetzner.labels()) != 1 {
		t.Error("the last one went before its hour was over")
	}
	f.endHour()
	f.gone(t)
}

// The limit is what may be paid for in an hour: builds beyond it wait, and a server that is gone counts
// until the hour it cost is over.
func TestTemporaryServerLimit(t *testing.T) {
	f := newTemporaryFixture(t)
	f.settings(t, 1)
	f.hold = make(chan struct{})
	deps := f.deploys(t, 3)
	var done []chan struct{}
	for i, dep := range deps {
		done = append(done, f.begin(t, dep))
		if i == 1 {
			soon(t, "two builds", func() bool { return f.building() == 2 })
		}
	}
	f.says(t, deps[2], waitingForBuildServer)
	soon(t, "its log says why", func() bool { return strings.Contains(f.log(t, deps[2]), "as it may (1)") })
	if f.building() != 2 || f.ordered() != 1 {
		t.Errorf("%d builds at once on %d servers, want 2 on 1", f.building(), f.ordered())
	}
	close(f.hold)
	for i := range done {
		<-done[i]
		f.isLive(t, deps[i])
	}
	f.endHour()
	f.gone(t)
	if dep := f.run(t, f.deploy(t)); !strings.Contains(dep.StatusDetail, "as it may (1)") || f.ordered() != 1 {
		t.Errorf("a second server in the hour: %s, %d ordered", dep.StatusDetail, f.ordered())
	}
	f.s.builders.mu.Lock()
	for id := range f.s.builders.orders {
		f.s.builders.orders[id] = time.Now().Add(-buildServerHour)
	}
	f.s.builders.mu.Unlock()
	f.isLive(t, f.run(t, f.deploy(t)))
	if f.ordered() != 2 {
		t.Errorf("in the next hour: %d ordered", f.ordered())
	}
}

// A server that builds into its second hour counts for that hour too.
func TestTemporaryServerSecondHour(t *testing.T) {
	var b buildServers
	st := hetznerSettings{MaxServers: 1, BuildsPerServer: 1}
	dep := Deployment{ID: ids.New()}
	server := b.order(dep.ID, st)
	b.settle(server, nil, true)
	if on, ok := b.take(dep, []uuid.UUID{server.id}, 0); !ok || on != server.id {
		t.Fatal("no place")
	}
	b.orders[server.id] = time.Now().Add(buildServerMargin - buildServerHour)
	if retired, stays := b.retire(server.id); retired || !stays {
		t.Fatal("a server went while it was building")
	}
	b.release(server.id, dep.ID)
	if retired, _ := b.retire(server.id); !retired {
		t.Fatal("an idle server stayed")
	}
	b.forget(server.id)
	if b.order(dep.ID, st) != nil {
		t.Error("another server in the hour the first one is paid for")
	}
}

// A server is ordered only for a build that none of the free places is for, those of servers that are
// starting among them.
func TestShortOfPlaces(t *testing.T) {
	var b buildServers
	st := hetznerSettings{MaxServers: 9, BuildsPerServer: 2}
	own, dep := ids.New(), func(age int) Deployment { return Deployment{ID: ids.New(), CreatedAt: time.Unix(int64(1000-age), 0)} }
	one, two, three := dep(3), dep(2), dep(1)
	b.take(one, nil, 1)
	if !b.short(one, nil, 1) {
		t.Fatal("there is no server at all")
	}
	starting := b.order(one.ID, st)
	on := []uuid.UUID{starting.id}
	for _, d := range []Deployment{one, two, three} {
		if _, ok := b.take(d, on, 1); ok {
			t.Fatal("a place on a server that is starting")
		}
	}
	if b.short(one, on, 1) || b.short(two, on, 1) || !b.short(three, on, 1) {
		t.Error("two places on the server that starts are for the two oldest")
	}
	if b.short(three, append(on, own), 1) {
		t.Error("the free place on one's own is not counted")
	}
	b.settle(starting, nil, true)
	if _, ok := b.take(three, on, 1); ok {
		t.Error("the youngest goes first")
	}
	for _, d := range []Deployment{two, one} {
		if _, ok := b.take(d, on, 1); !ok {
			t.Error("the oldest two do not get the server")
		}
	}
}

// Of the temporary servers the fullest gets the next build, and one's own come before them.
func TestWhereABuildGoes(t *testing.T) {
	var b buildServers
	st := hetznerSettings{MaxServers: 9, BuildsPerServer: 3}
	empty, fuller := b.order(uuid.Nil, st), b.order(uuid.Nil, st)
	b.settle(empty, nil, true)
	b.settle(fuller, nil, true)
	own := ids.New()
	on := func(servers ...uuid.UUID) uuid.UUID {
		id, _ := b.take(Deployment{ID: ids.New()}, servers, 1)
		return id
	}
	on(fuller.id)
	if got := on(empty.id, fuller.id); got != fuller.id {
		t.Error("the emptier one gets it")
	}
	if got := on(fuller.id, own, empty.id); got != own {
		t.Error("one's own does not come first")
	}
	if got := on(fuller.id, own, empty.id); got != fuller.id {
		t.Error("a full one of one's own gets it")
	}
	fuller.replaced = true
	if got := on(fuller.id, empty.id); got != empty.id {
		t.Error("one of a kind that was changed gets it")
	}
}

// A server that has nothing to build stays while a build waits for a place on it.
func TestTemporaryServerStaysForAWaitingBuild(t *testing.T) {
	var b buildServers
	st := hetznerSettings{MaxServers: 2, BuildsPerServer: 1}
	x, y := b.order(uuid.Nil, st), b.order(uuid.Nil, st)
	b.settle(x, nil, true)
	b.settle(y, nil, true)
	both := []uuid.UUID{x.id, y.id}
	one, two, waits := Deployment{ID: ids.New()}, Deployment{ID: ids.New()}, Deployment{ID: ids.New(), CreatedAt: time.Now()}
	first, _ := b.take(one, both, 0)
	b.take(two, both, 0)
	if _, ok := b.take(waits, both, 0); ok {
		t.Fatal("a third place")
	}
	b.release(first, one.ID)
	if gone := b.spares(); len(gone) != 0 {
		t.Fatal("the server that has a place for it is deleted")
	}
	if retired, stays := b.retire(first); retired || !stays {
		t.Fatal("it is deleted at the end of its hour")
	}
	if on, ok := b.take(waits, both, 0); !ok || on != first {
		t.Fatal("it does not get the place")
	}
	b.release(first, waits.ID)
	if gone := b.spares(); len(gone) != 1 || gone[0].id != first {
		t.Errorf("deleted: %v, want the one with nothing to build", gone)
	}
	if on, ok := b.take(waits, []uuid.UUID{first}, 9); ok {
		t.Errorf("a place on %v, which is being deleted", on)
	}
}

// When Hetzner gives no more servers, a build waits for a place on one there is.
func TestBuildWaitsAtHetznersLimit(t *testing.T) {
	f := newTemporaryFixture(t)
	f.hold = make(chan struct{})
	deps := f.deploys(t, 3)
	var done []chan struct{}
	for _, dep := range deps[:2] {
		done = append(done, f.begin(t, dep))
	}
	soon(t, "two builds", func() bool { return f.building() == 2 })
	f.hetzner.set(func() { f.hetzner.refuse = "resource_limit_exceeded" })
	done = append(done, f.begin(t, deps[2]))
	soon(t, "its log says why", func() bool { return strings.Contains(f.log(t, deps[2]), "Hetzner: server limit reached") })
	f.says(t, deps[2], waitingForBuildServer)
	close(f.hold)
	for i := range done {
		<-done[i]
		f.isLive(t, deps[i])
	}
	if n := f.ordered(); n != 1 {
		t.Errorf("%d servers ordered", n)
	}
}

// A newer push cancels the deployment that ordered a server: the server comes all the same, for the build
// that waits for it.
func TestOrderOutlivesItsDeployment(t *testing.T) {
	f := newTemporaryFixture(t)
	join := make(chan struct{})
	f.hetzner.onCreate = func(in hetznerCreate) {
		<-join
		f.joinTemporary(t, uuid.MustParse(in.Labels[labelBuildNode]))
	}
	deps := f.deploys(t, 2)
	first := f.begin(t, deps[0])
	f.says(t, deps[0], waitingForHetzner)
	soon(t, "an order", func() bool { return f.ordered() == 1 })
	second := f.begin(t, deps[1])
	f.says(t, deps[1], waitingForHetzner)
	if n, err := f.store.DeploysInProgress(t.Context()); err != nil || n != 0 {
		t.Errorf("%d in progress, %v: a restart of Servera breaks nothing of them", n, err)
	}
	f.s.deployer.cancel(deps[0].ID)
	<-first
	close(join)
	<-second
	f.isLive(t, deps[1])
	if n := f.ordered(); n != 1 {
		t.Errorf("%d servers ordered, want 1", n)
	}
	f.endHour()
	f.gone(t)
}

// The token goes only when nothing it paid for is left.
func TestDisconnectHetznerLeavesNoServer(t *testing.T) {
	f := newTemporaryFixture(t)
	f.isLive(t, f.run(t, f.deploy(t)))
	disconnect := func(query string) (int, string) {
		w := httptest.NewRecorder()
		f.s.deleteHetzner(w, f.request(t, http.MethodDelete, "/settings/hetzner"+query, ""))
		return w.Code, w.Body.String()
	}
	connected := func() bool {
		c, _, err := f.s.hetzner(t.Context())
		return err == nil && c != nil
	}
	build, server := ids.New(), f.s.builders.usable()[0].id
	f.s.builders.take(Deployment{ID: build}, []uuid.UUID{server}, 0)
	if code, body := disconnect("?force=true"); code != http.StatusConflict || !connected() {
		t.Errorf("while it builds: %d %s", code, body)
	}
	f.s.releaseBuildServer(server, build)

	f.hetzner.set(func() { f.hetzner.keep = true })
	if code, body := disconnect(""); code != http.StatusConflict || !connected() || !strings.Contains(body, "try again later") {
		t.Errorf("the server could not be deleted: %d %s", code, body)
	}
	f.hetzner.set(func() { f.hetzner.keep = false })
	if code, body := disconnect(""); code != http.StatusNoContent || connected() {
		t.Errorf("%d %s", code, body)
	}
	f.gone(t)

	f.settings(t, 1)
	f.hetzner.set(func() { f.hetzner.revoked = true })
	if code, _ := disconnect(""); code != http.StatusConflict || !connected() {
		t.Errorf("a token that does not work: %d", code)
	}
	if code, body := disconnect("?force=true"); code != http.StatusNoContent || connected() {
		t.Errorf("forced: %d %s", code, body)
	}
}

func TestHetznerSettings(t *testing.T) {
	f := newTemporaryFixture(t)
	f.exec(t, `DELETE FROM settings WHERE key=$1`, settingHetzner)
	put := func(body string) (int, string) {
		w := httptest.NewRecorder()
		f.s.putHetzner(w, f.request(t, http.MethodPut, "/settings/hetzner", body))
		return w.Code, w.Body.String()
	}
	if code, body := put(`{"token":"good"}`); code != http.StatusOK || !strings.Contains(body, `"maxServers":2`) || !strings.Contains(body, `"buildsPerServer":2`) {
		t.Errorf("connected: %d %s", code, body)
	}
	if code, _ := put(`{"maxServers":21}`); code != http.StatusBadRequest {
		t.Errorf("too many: %d", code)
	}
	if code, body := put(`{"maxServers":5}`); code != http.StatusOK || !strings.Contains(body, `"maxServers":5`) {
		t.Errorf("changed: %d %s", code, body)
	}
	if code, _ := put(`{"token":"bad"}`); code != http.StatusBadRequest {
		t.Errorf("a bad token: %d", code)
	}
	// Another kind of server: the one there is gets no more builds, and goes once it has none.
	f.isLive(t, f.run(t, f.deploy(t)))
	if code, body := put(`{"serverType":"big","location":"fsn1"}`); code != http.StatusOK {
		t.Errorf("another type: %d %s", code, body)
	}
	f.gone(t)
	f.s.doorNow.Store(&doorSetting{Kind: doorNone})
	if code, _ := put(`{"maxServers":1}`); code != http.StatusConflict {
		t.Errorf("a private installation: %d", code)
	}
}

// After a crash, what is not known goes; what is known and what is not ours stays.
func TestSweepBuildServers(t *testing.T) {
	f := newTemporaryFixture(t)
	f.s.builders.mu.Lock()
	known := f.s.builders.order(f.deployment.ID, hetznerSettings{MaxServers: 1})
	f.s.builders.mu.Unlock()
	used, left := known.id, ids.New()
	for i, id := range []uuid.UUID{used, left} {
		if _, err := f.store.CreateTemporaryNode(t.Context(), id, "servera-build-"+id.String(), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	f.hetzner.servers = map[int64]map[string]string{
		1: {labelInstallation: f.install, labelBuildNode: used.String()},
		2: {labelInstallation: f.install, labelBuildNode: left.String()},
		3: {labelInstallation: ids.New().String(), labelBuildNode: left.String()}, // another installation's
		4: {},                                                                     // somebody's own
		5: {labelInstallation: f.install},
	}
	if err := f.s.sweepBuildServers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, there := f.hetzner.servers[2]; there || len(f.hetzner.servers) != 4 {
		t.Errorf("servers after the sweep: %v", f.hetzner.servers)
	}
	nodes, err := f.store.ListTemporaryNodes(t.Context())
	if err != nil || len(nodes) != 1 || nodes[0].ID != used {
		t.Errorf("nodes after the sweep: %v %v", nodes, err)
	}
}

// A temporary server is on the private network and in nothing else.
func TestTemporaryServerIsInNoList(t *testing.T) {
	f := newTemporaryFixture(t)
	ctx := t.Context()
	id := ids.New()
	if _, err := f.store.CreateTemporaryNode(ctx, id, "servera-build-x", []byte("x")); err != nil {
		t.Fatal(err)
	}
	f.joinTemporary(t, id)
	nodes, err := f.store.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ID == id {
			t.Error("it is among the servers")
		}
	}
	for _, online := range f.s.hub.OnlineNodes() {
		if online == id {
			t.Error("it is among the online servers")
		}
	}
	ds, err := f.s.desiredState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if ds.Mesh == nil || len(ds.Mesh.Peers) != 1 || len(ds.Routes) > 0 || len(ds.Workloads) > 0 {
		t.Errorf("a temporary server is told %+v", ds)
	}
	if ds, err = f.s.desiredState(ctx, f.home); err != nil || ds.Mesh == nil || len(ds.Mesh.Peers) != 1 {
		t.Errorf("the service's server does not reach it: %+v %v", ds.Mesh, err)
	}
}
