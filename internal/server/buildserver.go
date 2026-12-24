package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// Build servers (ADR 0120): a service that asks for one is built on a server an administrator made one,
// or on one ordered at Hetzner (temporaryserver.go), and the image is copied to the server the service
// runs on.

// buildServerPoll is how often a build that waits for a build server looks again.
var buildServerPoll = 3 * time.Second

// buildServers knows what is being built on which build server, and what waits for a place.
type buildServers struct {
	mu     sync.Mutex
	builds map[uuid.UUID]map[uuid.UUID]time.Time // since when, by server and deployment
	waits  map[uuid.UUID]buildWait               // by deployment
	temporaryServers
}

type buildWait struct {
	since   time.Time   // when the deployment was made: the oldest is next
	servers []uuid.UUID // that can build it, temporary ones that are starting among them
}

func (w buildWait) before(o buildWait) bool { return w.since.Before(o.since) }

// take gives a deployment a place on the least busy of the servers that has one free which nobody older
// waits for, and on a temporary one when none of one's own has. Without one it waits, until it takes one or
// leaves.
func (b *buildServers) take(dep Deployment, servers []uuid.UUID, places int) (uuid.UUID, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	me := buildWait{dep.CreatedAt, servers}
	delete(b.waits, dep.ID)
	var best uuid.UUID
	found := false
	for _, id := range servers {
		older := 0
		for _, w := range b.waits {
			if w.before(me) && slices.Contains(w.servers, id) {
				older++
			}
		}
		if b.ready(id) && older < b.free(id, places) && (!found || b.rather(id, best)) {
			best, found = id, true
		}
	}
	if !found {
		if b.waits == nil {
			b.waits = map[uuid.UUID]buildWait{}
		}
		b.waits[dep.ID] = me
		return best, false
	}
	if b.builds == nil {
		b.builds = map[uuid.UUID]map[uuid.UUID]time.Time{}
	}
	if b.builds[best] == nil {
		b.builds[best] = map[uuid.UUID]time.Time{}
	}
	b.builds[best][dep.ID] = time.Now()
	return best, true
}

// leave ends a deployment's wait.
func (b *buildServers) leave(deployment uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.waits, deployment)
}

// release gives a place back; once it is given back this does nothing.
func (b *buildServers) release(server, deployment uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.builds[server], deployment)
	if len(b.builds[server]) == 0 {
		delete(b.builds, server)
	}
}

// on are the deployments a server builds for others now, and since when.
func (b *buildServers) on(server uuid.UUID) map[uuid.UUID]time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.builds[server])
}

// buildsUpload reports whether a build server is building this upload: it may read no other.
func (s *Server) buildsUpload(ctx context.Context, server, upload uuid.UUID) bool {
	for id := range s.builders.on(server) {
		if dep, err := s.store.GetDeployment(ctx, id); err == nil && dep.Source.Upload == upload.String() {
			return true
		}
	}
	return false
}

// build makes a deployment's image and leaves it on home, the server the service runs on: built there, or
// on the build server the deployment has a place on.
func (d *deployer) build(ctx context.Context, dep Deployment, home uuid.UUID, builder *Node, req protocol.BuildRequest) (protocol.BuildResult, error) {
	var res protocol.BuildResult
	on := home
	if builder != nil {
		on = builder.ID
	}
	err := d.srv.hub.RequestOK(ctx, on, protocol.RequestBuild, req, func(lines []protocol.LogLine) {
		out := make([]LogLine, len(lines))
		for i, l := range lines {
			out[i] = LogLine{TS: l.TS, Stream: "build", Line: l.Line}
		}
		_ = d.srv.store.AppendLogs(context.Background(), dep.ID, "build", out)
	}, &res)
	if err != nil {
		if on != home && noRoom(err) {
			d.logf(dep.ID, "build", "%s", err)
			if builder.Temporary {
				return res, errors.New("the build server at Hetzner has no disk space left: choose one with a larger disk in Settings → Sources, then deploy again")
			}
			err = fmt.Errorf("the disk of %s is full. Make room on it, then deploy again", builder.Name)
		} else if on != home && cutOff(err) && ctx.Err() == nil {
			err = fmt.Errorf("%s: %w", builder.Name, err)
		}
		return res, err
	}
	// The name that was asked for, whatever the server says: it could name another service's build.
	dep.Image, res.Image = req.Image, req.Image
	// Built a second time, after a restart of Servera, it has the name of the first.
	if err := d.srv.store.ForgetImages(ctx, dep.ID); err != nil {
		return res, err
	}
	if on == home {
		return res, nil
	}
	if builder.Temporary {
		defer d.srv.releaseBuildServer(on, dep.ID) // not before the copy: it may be deleted once nothing builds on it
	} else {
		d.srv.builders.release(on, dep.ID)
	}
	if err := d.srv.store.RecordImage(ctx, dep.ID, on, 0); err != nil {
		return res, err
	}
	return res, d.bringImage(ctx, dep, *builder, home)
}

// bringImage copies a deployment's image from its build server to home. A server that is away for a moment
// is waited for: the build is not thrown away for it.
func (d *deployer) bringImage(ctx context.Context, dep Deployment, builder Node, home uuid.UUID) error {
	s := d.srv
	to, err := s.store.GetNode(ctx, home)
	if err != nil {
		return err
	}
	says := d.saysWhile(ctx, dep)
	defer says("")
	for deadline := time.Now().Add(placementWait); ; {
		here, there := s.hub.Online(home), s.hub.Online(builder.ID)
		err = errors.New("it is offline")
		if there {
			err = errors.New("the server it runs on is offline")
		}
		if here && there {
			says("Copying the image to " + to.Name)
			if err = s.ensureImageOn(ctx, dep, home); err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		if _, gone := s.store.GetNode(ctx, builder.ID); errors.Is(gone, ErrNotFound) {
			return fmt.Errorf("copy the image from %s: it was removed. Deploy again", builder.Name)
		}
		if here && there && !cutOff(err) && s.hub.Online(builder.ID) && s.hub.Online(home) || time.Now().After(deadline) {
			return fmt.Errorf("copy the image from %s: %s", builder.Name, err) // not %w: its build is not started over
		}
		says(waitingForServer)
		if err := d.pauseBuild(ctx, dep); err != nil {
			return err
		}
	}
}

// buildServer gives a deployment a place on a build server for home, the oldest first, and starts the clock
// of its build. The caller releases the place. A build server that is away is waited for as the service's
// own server is (placeWaiting).
func (d *deployer) buildServer(ctx context.Context, dep Deployment, home uuid.UUID) (Node, error) {
	s := d.srv
	defer s.dropSpares() // one may have been kept for it
	defer s.builders.leave(dep.ID)
	says := d.saysWhile(ctx, dep)
	began, noted := time.Now(), ""
	deadline := began.Add(placementWait)
	for {
		servers, away, why, err := s.buildServersFor(ctx, home, dep.Config.Build.Builder == model.BuilderStatic)
		switch {
		case err != nil:
			return Node{}, err
		case s.held(): // the home is about to move: it waits on there
			says(waitingForBuildServer)
		default:
			if len(servers) > 0 {
				deadline = time.Now().Add(placementWait)
			}
			if id, ok := s.builders.take(dep, servers, maxConcurrentBuilds); ok {
				n, err := d.beginOn(ctx, dep, id)
				if errors.Is(err, ErrNotFound) {
					continue // removed just now
				}
				return n, err
			}
			starting, problem, err := s.orderFor(ctx, dep, home, servers, began)
			if err != nil {
				return Node{}, err
			}
			switch {
			case starting:
				says(waitingForHetzner)
			case len(servers) > 0:
				says(waitingForBuildServer)
			case away && (time.Now().Before(deadline) || bringsBack(dep)):
				s.builders.leave(dep.ID)
				says(waitingForServer)
			default:
				return Node{}, errors.New(cmp.Or(problem, why))
			}
			if problem != "" && problem != noted {
				noted = problem
				d.logf(dep.ID, "build", "%s", problem)
			}
		}
		if err := d.pauseBuild(ctx, dep); err != nil {
			return Node{}, err
		}
	}
}

// beginOn starts a build's clock on the server it has a place on. On an error the place is given back:
// ErrNotFound when the server is gone.
func (d *deployer) beginOn(ctx context.Context, dep Deployment, server uuid.UUID) (Node, error) {
	n, err := d.srv.store.GetNode(ctx, server)
	if err == nil {
		if building, dbErr := d.srv.store.StartBuild(ctx, dep.ID); dbErr != nil {
			err = dbErr
		} else if !building {
			err = errOver // deleted or cancelled while it waited
		}
	}
	if err != nil {
		d.srv.releaseBuildServer(server, dep.ID)
		return Node{}, err
	}
	d.logf(dep.ID, "build", "Building on %s", n.Name)
	return n, nil
}

// saysWhile returns what says on a deployment, and in its log, what it is doing meanwhile; "" ends it.
func (d *deployer) saysWhile(ctx context.Context, dep Deployment) func(string) {
	said := ""
	return func(detail string) {
		if detail == said {
			return
		}
		said = detail
		_, _ = d.srv.store.SetProgressDetail(context.WithoutCancel(ctx), dep.ID, StatusBuilding, detail)
		if detail != "" {
			d.logf(dep.ID, "build", "%s", detail)
		}
	}
}

// pauseBuild waits a moment; errOver when the deployment has its end meanwhile. Deleting its service ends
// it without a word to whoever waits here.
func (d *deployer) pauseBuild(ctx context.Context, dep Deployment) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(buildServerPoll):
	}
	if cur, err := d.srv.store.GetDeployment(ctx, dep.ID); errors.Is(err, ErrNotFound) || err == nil && cur.Status != StatusBuilding {
		return errOver
	}
	return nil
}

// buildServersFor are the build servers that can build for home now, with the temporary ones that are still
// starting. Without one, why says what is wrong,
// and away whether waiting may mend it.
func (s *Server) buildServersFor(ctx context.Context, home uuid.UUID, static bool) (servers []uuid.UUID, away bool, why string, err error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, false, "", err
	}
	i := slices.IndexFunc(nodes, func(n Node) bool { return n.ID == home })
	if i < 0 {
		return nil, false, "the server this service ran on was removed: deploy again", nil
	}
	to := nodes[i]
	if to.BuildServer { // the service is still on it: nothing to copy
		return []uuid.UUID{home}, false, "", nil
	}
	for _, t := range s.builders.usable() {
		if !t.ready && archFits(t.settings.Arch, to) {
			servers = append(servers, t.id)
		} else if n, err := s.store.GetNode(ctx, t.id); t.ready && err == nil {
			nodes = append(nodes, n)
		}
	}
	others := false // of another processor
	for _, n := range nodes {
		switch {
		case !n.BuildServer || s.hub.witness(n.ID):
		case !sameArch(n, to): // an image runs on the processor it was built for (ADR 0089)
			others = true
		case !s.hub.Online(n.ID):
			away = true
		case !s.hub.hasFeature(n.ID, protocol.FeatureImageCopy) || static && !s.hub.hasFeature(n.ID, protocol.FeatureStaticBuild):
			why = n.Name + " needs an update before it can build for other servers: update Servera on it (Settings → Updates → Update Servers), then deploy again"
		case n.MeshIndex == nil || to.MeshIndex == nil:
			why = fmt.Sprintf("%s does not reach %s: they have no private network yet", n.Name, to.Name)
		default:
			if ok, known := s.meshWay(n, to, time.Now()); !ok && known {
				why = noMesh(n, to)
				continue
			}
			servers = append(servers, n.ID)
		}
	}
	switch {
	case !s.hub.Online(home):
		return nil, true, "server offline: " + to.Name + ", the server this service runs on, is offline", nil
	case (len(servers) > 0 || away || why != "") && !s.hub.hasFeature(home, protocol.FeatureImageNames):
		return nil, false, olderThanBuildServers, nil
	case len(servers) > 0:
		return servers, false, "", nil
	case why != "":
	case away:
		why = "no build server is online: deploy again when one is back"
	case others:
		why = fmt.Sprintf("no build server has the processor of %s (%s): turn off Build on a build server, or add one that has it", to.Name, nodeArch(to))
	default:
		why = "there is no build server: turn off Build on a build server, make a server one in Servers, or connect Hetzner in Settings → Sources"
	}
	return nil, away, why, nil
}

const olderThanBuildServers = "this server's agent is older than build servers: update Servera on it (Settings → Updates → Update Servers), then deploy again"

// cannotBuild says why a server cannot be made a build server, or "" when it can.
func (s *Server) cannotBuild(ctx context.Context, n Node, nodes []Node) string {
	switch {
	case s.isControlPlaneNode(ctx, n.ID):
		return "Servera itself runs on " + n.Name + ": choose another server for builds"
	case s.hub.witness(n.ID):
		return n.Name + " only votes on automatic takeover: choose another server for builds"
	case !slices.ContainsFunc(nodes, func(o Node) bool { return o.ID != n.ID && sameArch(n, o) }):
		return fmt.Sprintf("%s is %s, and none of your other servers is: it cannot build for them", n.Name, nodeArch(n))
	}
	return ""
}

// buildsFor names the services that are set to build on a build server.
func (s *Store) buildsFor(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT sv.name FROM service_instances si
		JOIN services sv ON sv.id=si.service_id AND sv.deleted_at IS NULL
		JOIN environments e ON e.id=si.environment_id AND e.deleted_at IS NULL
		WHERE si.config->'build'->>'buildServer'='true' AND coalesce(si.config->'source'->>'type','') IN ('repo','') ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
