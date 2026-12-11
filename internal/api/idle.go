package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Idle sleep.
//
// A project nobody has used for idle.days is scaled to zero to give its
// memory reservation back to the cluster, and its owner is told how to bring
// it back. idle.warn_days before that the owner gets a heads-up.
//
// "Used" means any of: an HTTP request through Traefik, a deploy, outbound
// traffic seen by the egress proxy, or a wake. Request counts come from
// Traefik's per-service Prometheus counters, scraped every sweep; a counter
// that moved means the project got traffic since the last scrape.
//
// Projects with no HTTP traffic of their own (bots, cron-style workers whose
// egress isn't proxied) look idle by this measure; an admin marks those
// idle_exempt.
//
// Nothing sleeps until tracking has run for idle.days: before the first
// scrape nobody's last request is known, and treating that as "never" would
// put every project to sleep on rollout.

const (
	cfgIdleEnabled       = "idle.enabled"
	cfgIdleDays          = "idle.days"
	cfgIdleWarnDays      = "idle.warn_days"
	cfgIdleTrackingSince = "idle.tracking_since"

	defaultIdleDays     = 30
	defaultIdleWarnDays = 3

	traefikMetricsPort = 9101
	colorIdle          = "#8B8D98"
)

type idleSettings struct {
	Enabled       bool       `json:"enabled"`
	Days          int        `json:"days"`
	WarnDays      int        `json:"warn_days"`
	TrackingSince *time.Time `json:"tracking_since,omitempty"`
}

func (s *Server) loadIdleSettings(ctx context.Context) idleSettings {
	cfg, _ := s.store.GetSystemConfig(ctx)
	st := idleSettings{Enabled: cfg[cfgIdleEnabled] == "true", Days: defaultIdleDays, WarnDays: defaultIdleWarnDays}
	if n, err := strconv.Atoi(cfg[cfgIdleDays]); err == nil && n > 0 {
		st.Days = n
	}
	if n, err := strconv.Atoi(cfg[cfgIdleWarnDays]); err == nil && n >= 0 {
		st.WarnDays = n
	}
	if t, err := time.Parse(time.RFC3339, cfg[cfgIdleTrackingSince]); err == nil {
		st.TrackingSince = &t
	}
	return st
}

func (st idleSettings) idleFor() time.Duration { return time.Duration(st.Days) * 24 * time.Hour }
func (st idleSettings) warnFor() time.Duration { return time.Duration(st.WarnDays) * 24 * time.Hour }

// sleepAt is when a project last active at lastActivity goes to sleep. With
// warnings on, the owner always gets warn_days' notice: a project that is
// already past its idle window (policy just switched on, or days lowered)
// sleeps warn_days after its warning, not immediately.
func (st idleSettings) sleepAt(lastActivity time.Time, warnedAt *time.Time) time.Time {
	at := lastActivity.Add(st.idleFor())
	if st.WarnDays > 0 {
		if warnedAt == nil || warnedAt.Before(lastActivity) {
			// Not warned for this idle stretch yet; the earliest it can be is
			// warn_days from now.
			if min := time.Now().Add(st.warnFor()); at.Before(min) {
				at = min
			}
		} else if min := warnedAt.Add(st.warnFor()); at.Before(min) {
			at = min
		}
	}
	return at
}

// ---- Traffic tracking ----------------------------------------------------------

// parseTraefikRequests sums traefik_service_requests_total per service label
// (across code / method / protocol).
func parseTraefikRequests(r io.Reader) map[string]float64 {
	out := map[string]float64{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "traefik_service_requests_total{") {
			continue
		}
		i := strings.Index(line, `service="`)
		if i < 0 {
			continue
		}
		rest := line[i+len(`service="`):]
		j := strings.IndexByte(rest, '"')
		k := strings.LastIndexByte(line, '}')
		if j < 0 || k < 0 {
			continue
		}
		fields := strings.Fields(line[k+1:])
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		out[rest[:j]] += v
	}
	return out
}

// slugForService maps a Traefik service name ("proj-<slug>-<svc>-<port>@provider")
// to the project slug. slugs must be sorted longest first so "foo-bar" wins
// over "foo" for "proj-foo-bar-app-80@kubernetes".
func slugForService(service string, slugsLongestFirst []string) string {
	if !strings.HasPrefix(service, "proj-") {
		return ""
	}
	rest := service[len("proj-"):]
	for _, s := range slugsLongestFirst {
		if strings.HasPrefix(rest, s+"-") {
			return s
		}
	}
	return ""
}

// trafficTracker remembers the last counter values per node so each scrape
// can tell which projects got requests in between.
type trafficTracker struct {
	prev map[string]map[string]float64 // node IP → service → count
}

// activeServices compares one node's scrape with its previous one. A node
// with no previous scrape (first run, or it was unreachable last time) only
// sets the baseline. A counter series only exists once a request arrived,
// so a series new since last time counts too; a counter lower than before
// means Traefik restarted, and any requests since then count.
func (t *trafficTracker) activeServices(ip string, cur map[string]float64) []string {
	prev, seen := t.prev[ip]
	t.prev[ip] = cur
	if !seen {
		return nil
	}
	var out []string
	for svc, v := range cur {
		p, ok := prev[svc]
		switch {
		case !ok && v > 0, ok && v > p, ok && v < p && v > 0:
			out = append(out, svc)
		}
	}
	return out
}

func (s *Server) scrapeTraffic(ctx context.Context, t *trafficTracker) error {
	ips, err := s.deployer.NodeInternalIPs(ctx)
	if err != nil {
		return err
	}
	var slugs []string
	rows, err := s.store.Pool.Query(ctx, `SELECT slug FROM projects WHERE deleted_at IS NULL`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var sl string
		if rows.Scan(&sl) == nil {
			slugs = append(slugs, sl)
		}
	}
	rows.Close()
	sort.Slice(slugs, func(i, j int) bool { return len(slugs[i]) > len(slugs[j]) })

	client := &http.Client{Timeout: 10 * time.Second}
	active := map[string]bool{}
	scraped := 0
	for _, ip := range ips {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s:%d/metrics", ip, traefikMetricsPort), nil)
		resp, err := client.Do(req)
		if err != nil {
			delete(t.prev, ip) // re-baseline when it comes back
			continue
		}
		cur := parseTraefikRequests(resp.Body)
		resp.Body.Close()
		scraped++
		for _, svc := range t.activeServices(ip, cur) {
			if sl := slugForService(svc, slugs); sl != "" {
				active[sl] = true
			}
		}
	}
	if scraped == 0 {
		return errors.New("no Traefik metrics endpoint reachable")
	}
	// Tracking starts at the first successful scrape; see the file comment.
	if st := s.loadIdleSettings(ctx); st.TrackingSince == nil {
		_ = s.store.BulkSetSystemConfig(ctx, map[string]string{cfgIdleTrackingSince: time.Now().UTC().Format(time.RFC3339)}, nil)
	}
	if len(active) == 0 {
		return nil
	}
	list := make([]string, 0, len(active))
	for sl := range active {
		list = append(list, sl)
	}
	_, err = s.store.Pool.Exec(ctx, `UPDATE projects SET last_request_at = now() WHERE slug = ANY($1) AND deleted_at IS NULL`, list)
	return err
}

// ---- Sweep ------------------------------------------------------------------------

type idleProject struct {
	ID           uuid.UUID
	Slug         string
	Name         string
	Owner        string
	Status       string
	Exempt       bool
	LastActivity time.Time
	WarnedAt     *time.Time
	SleptAt      *time.Time
}

// lastActivitySQL: GREATEST skips NULLs; $1 (tracking start) is the floor so a
// project isn't judged on the time before requests were being counted.
const idleProjectSQL = `
SELECT p.id, p.slug, p.name, coalesce(u.email, ''), p.status, p.idle_exempt,
       GREATEST(p.created_at, p.last_pushed_at, p.last_request_at, p.woken_at,
                (SELECT max(e.last_seen) FROM egress_domain_stats e WHERE e.project_id = p.id),
                $1::timestamptz),
       p.idle_warned_at, p.slept_at
FROM projects p LEFT JOIN users u ON u.id = p.owner_id
WHERE p.deleted_at IS NULL`

func scanIdleProject(row pgx.Row, p *idleProject) error {
	return row.Scan(&p.ID, &p.Slug, &p.Name, &p.Owner, &p.Status, &p.Exempt, &p.LastActivity, &p.WarnedAt, &p.SleptAt)
}

func (s *Server) idleProjectByID(ctx context.Context, id uuid.UUID, st idleSettings) (*idleProject, error) {
	var p idleProject
	err := scanIdleProject(s.store.Pool.QueryRow(ctx, idleProjectSQL+` AND p.id = $2`, trackingFloor(st), id), &p)
	return &p, err
}

func trackingFloor(st idleSettings) time.Time {
	if st.TrackingSince != nil {
		return *st.TrackingSince
	}
	return time.Now() // not tracking yet: everyone counts as active now
}

func (s *Server) sweepIdle(ctx context.Context) error {
	st := s.loadIdleSettings(ctx)
	if !st.Enabled || st.TrackingSince == nil {
		return nil
	}
	rows, err := s.store.Pool.Query(ctx, idleProjectSQL+`
		AND p.status IN ('running','stopped','error') AND NOT p.idle_exempt
		AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.project_id = p.id
		                AND d.status IN ('pending','queued','building','pushing','deploying')
		                -- a 'pending' whose source never arrived sits there forever
		                AND d.created_at > now() - interval '1 hour')`, trackingFloor(st))
	if err != nil {
		return err
	}
	var list []idleProject
	for rows.Next() {
		var p idleProject
		if err := scanIdleProject(rows, &p); err != nil {
			rows.Close()
			return err
		}
		list = append(list, p)
	}
	rows.Close()

	alerts := s.loadAlertSettings(ctx)
	now := time.Now()
	var digest []slackField
	for _, p := range list {
		warnedThisStretch := p.WarnedAt != nil && !p.WarnedAt.Before(p.LastActivity)
		switch {
		case !now.Before(st.sleepAt(p.LastActivity, p.WarnedAt)) && (st.WarnDays == 0 || warnedThisStretch):
			if err := s.sleepProject(ctx, p.ID, p.Slug, "system", "idle-sweeper"); err != nil {
				log.Printf("idle: sleep %s: %v", p.Slug, err)
				continue
			}
			dm := s.notifyIdle(ctx, alerts, p.Owner, idleSleptAttachment(p, st, alerts.Dashboard))
			digest = append(digest, slackField{Title: "💤 " + p.Slug, Value: ownerNote(p.Owner, dm), Short: true})
		case st.WarnDays > 0 && !warnedThisStretch && !now.Before(p.LastActivity.Add(st.idleFor()-st.warnFor())):
			at := st.sleepAt(p.LastActivity, nil)
			dm := s.notifyIdle(ctx, alerts, p.Owner, idleWarnAttachment(p, st, at, alerts.Dashboard))
			_, _ = s.store.Pool.Exec(ctx, `UPDATE projects SET idle_warned_at = now() WHERE id = $1`, p.ID)
			if !dm {
				digest = append(digest, slackField{Title: "⏰ " + p.Slug, Value: ownerNote(p.Owner, dm) + " · " + at.Format("01-02 15:04") + " 休眠", Short: true})
			}
		}
	}
	// One channel message per sweep: everything put to sleep, plus warnings
	// that couldn't reach their owner directly.
	if len(digest) > 0 && alerts.Enabled && alerts.Webhook != "" {
		att := slackAttachment{
			Color: colorIdle, Fallback: fmt.Sprintf("[自动休眠] %d 个项目", len(digest)),
			Title:  "💤 闲置项目自动休眠",
			Text:   fmt.Sprintf("%d 天没有访问或部署的项目会缩容到 0，负责人可在项目页一键唤醒。", st.Days),
			Fields: digest, Footer: "iai 自动休眠", TS: now.Unix(),
		}
		if err := postSlack(ctx, alerts.Webhook, []slackAttachment{att}); err != nil {
			log.Printf("idle digest: %v", err)
		}
	}
	return nil
}

func ownerNote(owner string, dm bool) string {
	switch {
	case owner == "":
		return "无负责人"
	case dm:
		return owner + "（已私信）"
	}
	return owner + "（未能私信）"
}

// RunIdleSweeper scrapes Traefik and applies the idle policy every interval.
func (s *Server) RunIdleSweeper(ctx context.Context, interval time.Duration) {
	t := &trafficTracker{prev: map[string]map[string]float64{}}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if err := s.scrapeTraffic(ctx, t); err != nil {
			log.Printf("idle: traffic scrape: %v", err)
		} else if err := s.sweepIdle(ctx); err != nil {
			// Only sweep on a good scrape: with traffic unknown, an active
			// project could look idle.
			log.Printf("idle: sweep: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ---- Sleep / wake -------------------------------------------------------------

func (s *Server) sleepProject(ctx context.Context, id uuid.UUID, slug, actorType, actorID string) error {
	if err := s.deployer.ScaleApp(ctx, slug, 0); err != nil {
		return err
	}
	_, err := s.store.Pool.Exec(ctx, `UPDATE projects SET status = 'sleeping', slept_at = now() WHERE id = $1`, id)
	s.store.WriteAudit(ctx, actorType, actorID, "project.idle.sleep", &id, map[string]string{"slug": slug})
	return err
}

// wakeProject scales back to one replica and hands the project to the health
// reconciler as 'stopped'; it flips to 'running' once the pod is Ready.
func (s *Server) wakeProject(ctx context.Context, id uuid.UUID, slug, actorType, actorID string) error {
	if err := s.deployer.ScaleApp(ctx, slug, 1); err != nil {
		return err
	}
	_, err := s.store.Pool.Exec(ctx, `UPDATE projects SET status = 'stopped', slept_at = NULL, idle_warned_at = NULL, woken_at = now() WHERE id = $1`, id)
	s.store.WriteAudit(ctx, actorType, actorID, "project.idle.wake", &id, map[string]string{"slug": slug})
	return err
}

// ---- Notifications --------------------------------------------------------------

// notifyIdle DMs the owner; reports whether it got through. Without a bot
// token there's no DM, and the sweep digest in the channel carries it.
func (s *Server) notifyIdle(ctx context.Context, st alertSettings, owner string, att slackAttachment) bool {
	if !st.Enabled || st.BotToken == "" || owner == "" {
		return false
	}
	if err := dmByEmail(ctx, st.BotToken, owner, []slackAttachment{att}); err != nil {
		log.Printf("idle DM %s: %v", owner, err)
		return false
	}
	return true
}

func projectLink(dash, slug string) string {
	if dash == "" {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(dash, "/"), "/ops") + "/projects/" + slug
}

func idleDays(t time.Time) int { return int(time.Since(t).Hours() / 24) }

func idleWarnAttachment(p idleProject, st idleSettings, at time.Time, dash string) slackAttachment {
	return slackAttachment{
		Color: colorWarn, Fallback: fmt.Sprintf("[即将休眠] %s", p.Slug),
		Title: "⏰ 项目即将自动休眠 · " + p.Slug, TitleLink: projectLink(dash, p.Slug),
		Text: fmt.Sprintf("这个项目已经 %d 天没有访问或部署。如果到 %s 仍然没人使用，平台会把它缩容到 0，释放占用的资源；数据、环境变量和配置都会保留，随时可以唤醒。\n"+
			"想让它继续运行：打开一次项目网址，或重新部署一次即可。如果它是没有网页访问的后台任务，请联系平台管理员设为常驻。",
			idleDays(p.LastActivity), at.Format("01-02 15:04")),
		Fields: []slackField{
			{"项目", firstNonEmpty(p.Name, p.Slug), true},
			{"最近活跃", p.LastActivity.Format("2006-01-02"), true},
		},
		Footer: "iai 自动休眠", TS: time.Now().Unix(),
	}
}

func idleSleptAttachment(p idleProject, st idleSettings, dash string) slackAttachment {
	return slackAttachment{
		Color: colorIdle, Fallback: fmt.Sprintf("[已休眠] %s", p.Slug),
		Title: "💤 项目已自动休眠 · " + p.Slug, TitleLink: projectLink(dash, p.Slug),
		Text: fmt.Sprintf("这个项目已经 %d 天没有访问或部署，平台已把它缩容到 0。数据、环境变量和配置都保留着。\n"+
			"要恢复：在项目页点「唤醒」，或重新部署一次，大约一分钟后可以访问。", idleDays(p.LastActivity)),
		Fields: []slackField{
			{"项目", firstNonEmpty(p.Name, p.Slug), true},
			{"最近活跃", p.LastActivity.Format("2006-01-02"), true},
		},
		Footer: "iai 自动休眠", TS: time.Now().Unix(),
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// ---- HTTP ---------------------------------------------------------------------

// GET /v1/admin/idle-settings
func (s *Server) handleGetIdleSettings(w http.ResponseWriter, r *http.Request) {
	actor, _ := ActorFrom(r.Context())
	if !isAdminActor(actor) {
		writeError(w, http.StatusForbidden, "not_admin", "admin scope required")
		return
	}
	writeJSON(w, http.StatusOK, s.loadIdleSettings(r.Context()))
}

// PUT /v1/admin/idle-settings {enabled, days, warn_days}
func (s *Server) handlePutIdleSettings(w http.ResponseWriter, r *http.Request) {
	actor, _ := ActorFrom(r.Context())
	if !isAdminActor(actor) {
		writeError(w, http.StatusForbidden, "not_admin", "admin scope required")
		return
	}
	var in idleSettings
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if in.Days < 1 || in.Days > 365 {
		writeError(w, http.StatusBadRequest, "bad_days", "days must be between 1 and 365")
		return
	}
	if in.WarnDays < 0 || in.WarnDays >= in.Days {
		writeError(w, http.StatusBadRequest, "bad_warn_days", "warn_days must be at least 0 and less than days")
		return
	}
	kv := map[string]string{cfgIdleEnabled: strconv.FormatBool(in.Enabled), cfgIdleDays: strconv.Itoa(in.Days), cfgIdleWarnDays: strconv.Itoa(in.WarnDays)}
	if err := s.store.BulkSetSystemConfig(r.Context(), kv, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "db", err.Error())
		return
	}
	s.store.WriteAudit(r.Context(), string(actor.Kind), actor.identityString(), "idle.settings.update", nil, in)
	writeJSON(w, http.StatusOK, s.loadIdleSettings(r.Context()))
}

// GET /v1/projects/:slug/idle
func (s *Server) handleGetProjectIdle(w http.ResponseWriter, r *http.Request) {
	p := projectFrom(r.Context())
	actor, _ := ActorFrom(r.Context())
	ctx := r.Context()
	st := s.loadIdleSettings(ctx)
	ip, err := s.idleProjectByID(ctx, p.ID, st)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db", err.Error())
		return
	}
	out := map[string]any{
		"enabled":       st.Enabled,
		"days":          st.Days,
		"warn_days":     st.WarnDays,
		"tracking":      st.TrackingSince != nil,
		"exempt":        ip.Exempt,
		"last_activity": ip.LastActivity,
		"slept_at":      ip.SleptAt,
		"can_manage":    s.canManageProject(actor, p),
		"can_admin":     isAdminActor(actor),
	}
	if st.Enabled && st.TrackingSince != nil && !ip.Exempt && ip.SleptAt == nil {
		out["sleeps_at"] = st.sleepAt(ip.LastActivity, ip.WarnedAt)
	}
	writeJSON(w, http.StatusOK, out)
}

// PUT /v1/projects/:slug/idle {exempt} — admin only.
func (s *Server) handlePutProjectIdle(w http.ResponseWriter, r *http.Request) {
	actor, _ := ActorFrom(r.Context())
	if !isAdminActor(actor) {
		writeError(w, http.StatusForbidden, "not_admin", "only platform admins can exempt a project from idle sleep")
		return
	}
	p := projectFrom(r.Context())
	var in struct {
		Exempt bool `json:"exempt"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if _, err := s.store.Pool.Exec(r.Context(), `UPDATE projects SET idle_exempt = $2, idle_warned_at = NULL WHERE id = $1`, p.ID, in.Exempt); err != nil {
		writeError(w, http.StatusInternalServerError, "db", err.Error())
		return
	}
	s.store.WriteAudit(r.Context(), string(actor.Kind), actor.identityString(), "project.idle.exempt", &p.ID, in)
	writeJSON(w, http.StatusOK, in)
}

// POST /v1/projects/:slug/wake — anyone who can see the project.
func (s *Server) handleWakeProject(w http.ResponseWriter, r *http.Request) {
	p := projectFrom(r.Context())
	actor, _ := ActorFrom(r.Context())
	if p.Status != "sleeping" {
		writeError(w, http.StatusConflict, "not_sleeping", "project is not asleep")
		return
	}
	if err := s.wakeProject(r.Context(), p.ID, p.Slug, string(actor.Kind), actor.identityString()); err != nil {
		writeError(w, http.StatusInternalServerError, "scale", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

// POST /v1/projects/:slug/sleep — owner or admin, to free resources now.
func (s *Server) handleSleepProject(w http.ResponseWriter, r *http.Request) {
	p := projectFrom(r.Context())
	actor, _ := ActorFrom(r.Context())
	if !s.canManageProject(actor, p) {
		writeError(w, http.StatusForbidden, "not_authorised", "only the project owner or an admin can put this project to sleep")
		return
	}
	switch p.Status {
	case "running", "stopped", "error":
	default:
		writeError(w, http.StatusConflict, "bad_status", "project is "+string(p.Status))
		return
	}
	if err := s.sleepProject(r.Context(), p.ID, p.Slug, string(actor.Kind), actor.identityString()); err != nil {
		writeError(w, http.StatusInternalServerError, "scale", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sleeping"})
}
