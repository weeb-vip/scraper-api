package scrape_jobs

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	labelRun  = "weeb.vip/scrape-run"
	labelKind = "weeb.vip/scrape-kind"
	labelBase = "weeb.vip/scrape-base"
	// labelRequest ties together the runs one scrape request started.
	labelRequest = "weeb.vip/scrape-request"
	// labelPod marks a scrape's pod, so two of them can be kept off the same
	// node. The scheduled CronJobs' pods carry it too (weeb-argocd).
	labelPod        = "weeb.vip/scrape-pod"
	annoSummary     = "weeb.vip/scrape-summary"
	annoTriggeredBy = "weeb.vip/triggered-by"
	// The label the Job controller puts on a Job's pods.
	labelJobName = "batch.kubernetes.io/job-name"
	// envRun tells the scraper its run's name, for its progress events'
	// subject (scrape.runs.<run>.items).
	envRun = "SCRAPE_RUN"
	// envNats is where the scraper sends those events. It reports progress
	// only with both set.
	envNats = "NATSURL"
	// annoInstantiate is what kubectl (and Trigger) put on a Job made from a
	// CronJob by hand; the CronJob controller's own Jobs do not carry it.
	annoInstantiate = "cronjob.kubernetes.io/instantiate"
	// triggeredByKubectl names who started a run made with
	// `kubectl create job --from=cronjob/...`: the Job does not say who.
	triggeredByKubectl = "kubectl"

	defaultTTL   = int32(48 * 60 * 60)
	defaultLimit = 50
	defaultTail  = 1000
	maxTail      = 10000
	// The scraper writes very long lines when it logs a whole page.
	maxLogLine = 1 << 20
)

var (
	// ErrNotFound means there is no run by that name.
	ErrNotFound = errors.New("scrape run not found")
	// ErrBusy means a MAL scrape is already running and Force was not set.
	ErrBusy = errors.New("a scrape is already running")
)

// Status is a run's state, derived from its Job and pod.
type Status string

const (
	StatusPending   Status = "pending"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	// StatusCancelled and StatusUnknown only describe archived runs, whose
	// Job is gone: one cancelled from the admin panel, and one whose Job went
	// before its end was seen.
	StatusCancelled Status = "cancelled"
	StatusUnknown   Status = "unknown"
)

// Run is one execution of a scrape: a Job started from the admin panel, or
// one the CronJobs started on schedule.
type Run struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	CronJob string `json:"cronJob"`
	// Request is the scrape request that started this run with others,
	// when it was started by one.
	Request     string `json:"request,omitempty"`
	Scheduled   bool   `json:"scheduled"`
	TriggeredBy string `json:"triggeredBy,omitempty"`
	// ReportsProgress: the run's scraper sends per-item progress events,
	// so its items appear once it starts. False for runs that only log.
	ReportsProgress bool       `json:"reportsProgress"`
	Status          Status     `json:"status"`
	Reason          string     `json:"reason,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	Pod             string     `json:"pod,omitempty"`
	Command         []string   `json:"command,omitempty"`
	// Progress is the item counts from the scraper's progress events, when
	// there are any. Filled in by the HTTP layer from scrape_progress.
	Progress *RunProgress `json:"progress,omitempty"`
	// Archived: the Job is gone (48h after it finished) and this run comes
	// from what scrape_progress kept.
	Archived bool `json:"archived,omitempty"`
}

// Outcome is what a finished run achieved, which the Job's own status cannot
// say: the scraper exits 0 however many items failed inside it.
type Outcome string

const (
	OutcomeSucceeded             Outcome = "succeeded"
	OutcomeSucceededWithFailures Outcome = "succeeded_with_failures"
	OutcomeFailed                Outcome = "failed"
	OutcomeCancelled             Outcome = "cancelled"
)

// RunProgress is a run's item counts, for the run list's mini progress bar.
type RunProgress struct {
	Known    int `json:"known"`
	Done     int `json:"done"`
	Partial  int `json:"partial"`
	Failed   int `json:"failed"`
	Running  int `json:"running"`
	Retrying int `json:"retrying"`
	Queued   int `json:"queued"`
	// Outcome and OutcomeText are set once the run has finished.
	Outcome     Outcome `json:"outcome,omitempty"`
	OutcomeText string  `json:"outcomeText,omitempty"`
}

// EventType tells the log stream's reader what an Event carries.
type EventType string

const (
	// EventLog is one line of the scraper's output.
	EventLog EventType = "log"
	// EventStatus reports progress before or between log lines, such as
	// waiting for the pod to start.
	EventStatus EventType = "status"
	// EventEnd is the last event: the run's final state, as JSON.
	EventEnd EventType = "end"
)

// Event is one message on a run's log stream.
type Event struct {
	Type EventType
	Data string
	// Run is set on EventEnd.
	Run *Run
}

// LogOptions controls StreamLogs.
type LogOptions struct {
	// Follow keeps the stream open until the run ends.
	Follow bool
	// Tail is how many existing lines to send first (0 = default).
	Tail int
}

// ScrapeJobServiceImpl starts scrapes as Kubernetes Jobs and reports on them.
type ScrapeJobServiceImpl interface {
	Trigger(ctx context.Context, req TriggerRequest, triggeredBy string) (*Run, error)
	// Request starts one run per source of a uniform scrape request.
	Request(ctx context.Context, req ScrapeRequest, triggeredBy string) (*RequestResult, error)
	// Preview validates a scrape request and says what it would start,
	// without starting anything.
	Preview(ctx context.Context, req ScrapeRequest) ([]PlannedRun, error)
	List(ctx context.Context, limit int) ([]Run, error)
	Get(ctx context.Context, name string) (*Run, error)
	Cancel(ctx context.Context, name string) error
	StreamLogs(ctx context.Context, name string, opts LogOptions, emit func(Event) error) error
}

// ScrapeJobService is the Kubernetes-backed ScrapeJobServiceImpl.
type ScrapeJobService struct {
	client    kubernetes.Interface
	namespace string
	catalogue Catalogue
	now       func() time.Time
	// How often to re-check a pod that has not started, and how long to wait
	// for the Job to be marked finished after its log stream closes.
	pollPeriod    time.Duration
	settleTimeout time.Duration
}

// NewScrapeJobService builds the service for one namespace.
func NewScrapeJobService(client kubernetes.Interface, namespace string, catalogue Catalogue) ScrapeJobServiceImpl {
	return &ScrapeJobService{
		client:        client,
		namespace:     namespace,
		catalogue:     catalogue,
		now:           time.Now,
		pollPeriod:    2 * time.Second,
		settleTimeout: 15 * time.Second,
	}
}

// Trigger validates req, refuses to start a second MAL scrape or AniList sync
// unless forced, and creates the Job.
func (s *ScrapeJobService) Trigger(ctx context.Context, req TriggerRequest, triggeredBy string) (*Run, error) {
	plan, err := s.catalogue.Plan(req)
	if err != nil {
		return nil, err
	}

	cron, err := s.cronJob(ctx, plan.BaseCronJob)
	if err != nil {
		return nil, err
	}

	// Built before the busy check, so a run this CronJob cannot do is refused
	// as such rather than offered a "start anyway".
	job, err := s.buildJob(cron, plan, triggeredBy, s.jobName(plan.Kind))
	if err != nil {
		return nil, err
	}

	if !req.Force {
		if err := s.checkNotBusy(ctx, plan); err != nil {
			return nil, err
		}
	}

	created, err := s.client.BatchV1().Jobs(s.namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("creating Job: %w", err)
	}

	run := s.toRun(*created, nil)
	return &run, nil
}

// RequestResult is the runs one scrape request started, in source order.
type RequestResult struct {
	ID   string `json:"id"`
	Runs []Run  `json:"runs"`
}

// Request validates req against the source registry and starts one Job per
// source, all labelled with one request id. Every Job is built and every
// busy check made before the first is created, so a request that cannot
// start as a whole starts nothing.
func (s *ScrapeJobService) Request(ctx context.Context, req ScrapeRequest, triggeredBy string) (*RequestResult, error) {
	plans, jobs, err := s.planJobs(ctx, req, triggeredBy)
	if err != nil {
		return nil, err
	}
	id := s.requestID()
	for _, job := range jobs {
		job.Labels[labelRequest] = id
		job.Spec.Template.Labels[labelRequest] = id
	}
	// Once, after all the planning, right before the creates: the window
	// for two requests to both see nothing running is one List call wide.
	if !req.Force {
		if err := s.checkAllNotBusy(ctx, plans); err != nil {
			return nil, err
		}
	}

	result := &RequestResult{ID: id, Runs: make([]Run, 0, len(jobs))}
	for i, job := range jobs {
		created, err := s.client.BatchV1().Jobs(s.namespace).Create(ctx, job, metav1.CreateOptions{})
		if err != nil {
			return nil, s.undoStart(ctx, id, plans[i], result.Runs, err)
		}
		result.Runs = append(result.Runs, s.toRun(*created, nil))
	}
	return result, nil
}

// StartError is a request that failed while creating its Jobs: Source's
// could not be created. The runs created before it were deleted (Kept
// names any that could not be).
type StartError struct {
	Request string
	Source  string
	Kept    []string
	Deleted int
	Err     error
}

func (e *StartError) Error() string {
	msg := fmt.Sprintf("could not start the %s run of request %s: %v", e.Source, e.Request, e.Err)
	switch {
	case len(e.Kept) > 0:
		msg += fmt.Sprintf("; these runs it had started could not be removed: %s", strings.Join(e.Kept, ", "))
	case e.Deleted > 0:
		msg += fmt.Sprintf("; the %d run(s) it had started were removed, so nothing is running", e.Deleted)
	}
	return msg
}

func (e *StartError) Unwrap() error { return e.Err }

// undoStart deletes the Jobs a request created before one failed, best
// effort, so a request starts all its runs or none.
func (s *ScrapeJobService) undoStart(ctx context.Context, id string, failed JobPlan, started []Run, cause error) error {
	label := failed.Source
	if src, ok := findSource(failed.Source); ok {
		label = src.Label
	}
	e := &StartError{Request: id, Source: label, Err: cause}
	// Deleted even if the caller has gone away.
	ctx = context.WithoutCancel(ctx)
	background := metav1.DeletePropagationBackground
	for _, run := range started {
		err := s.client.BatchV1().Jobs(s.namespace).Delete(ctx, run.Name, metav1.DeleteOptions{PropagationPolicy: &background})
		if err != nil && !apierrors.IsNotFound(err) {
			e.Kept = append(e.Kept, run.Name)
			continue
		}
		e.Deleted++
	}
	return e
}

// PlannedRun is one run a scrape request would start.
type PlannedRun struct {
	Source  string `json:"source"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	// Command is the container's command line, as the run list shows it.
	Command []string `json:"command"`
	// Note says what the run does and how long it takes.
	Note string `json:"note,omitempty"`
	// Exclusive runs wait for any other MAL scrape.
	Exclusive bool `json:"exclusive"`
	// Error says why this run could not be planned (no command then);
	// the request as a whole would be refused for it.
	Error string `json:"error,omitempty"`
}

// Preview plans req exactly as Request would, from the same CronJobs, and
// returns the runs without creating them.
func (s *ScrapeJobService) Preview(ctx context.Context, req ScrapeRequest) ([]PlannedRun, error) {
	plans, jobs, errs, err := s.planJobsEach(ctx, req, "")
	if err != nil {
		return nil, err
	}
	out := make([]PlannedRun, len(plans))
	for i, plan := range plans {
		out[i] = PlannedRun{
			Source:    plan.Source,
			Kind:      string(plan.Kind),
			Summary:   plan.Summary,
			Note:      plan.Note,
			Exclusive: plan.Scraper,
		}
		if errs[i] != nil {
			// Only a refusal is shown as such; anything else stays in the
			// logs, as the handler does for a failed request.
			out[i].Error = "could not plan this run"
			if errors.Is(errs[i], ErrInvalidTrigger) {
				out[i].Error = strings.TrimPrefix(errs[i].Error(), ErrInvalidTrigger.Error()+": ")
			}
			continue
		}
		c := jobs[i].Spec.Template.Spec.Containers[0]
		out[i].Command = append(append([]string{}, c.Command...), c.Args...)
	}
	return out, nil
}

// planJobs validates req and builds its Jobs, without creating them.
func (s *ScrapeJobService) planJobs(ctx context.Context, req ScrapeRequest, triggeredBy string) ([]JobPlan, []*batchv1.Job, error) {
	plans, jobs, errs, err := s.planJobsEach(ctx, req, triggeredBy)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range errs {
		if e != nil {
			return nil, nil, e
		}
	}
	return plans, jobs, nil
}

// planJobsEach is planJobs with each source's Job error kept apart (a
// missing CronJob, an image that cannot run the sync), so a preview can
// show the other sources' plans. err is a request the registry refuses.
func (s *ScrapeJobService) planJobsEach(ctx context.Context, req ScrapeRequest, triggeredBy string) ([]JobPlan, []*batchv1.Job, []error, error) {
	plans, err := s.catalogue.PlanRequest(req)
	if err != nil {
		return nil, nil, nil, err
	}
	jobs := make([]*batchv1.Job, len(plans))
	errs := make([]error, len(plans))
	for i, plan := range plans {
		cron, err := s.cronJob(ctx, plan.BaseCronJob)
		if err == nil {
			jobs[i], err = s.buildJob(cron, plan, triggeredBy, s.jobName(plan.Kind))
		}
		errs[i] = err
	}
	return plans, jobs, errs, nil
}

// cronJob reads a CronJob a run is built on; a missing one is the
// request's fault (or the configuration's), not a cluster error.
func (s *ScrapeJobService) cronJob(ctx context.Context, name string) (*batchv1.CronJob, error) {
	cron, err := s.client.BatchV1().CronJobs(s.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, invalid("CronJob %s does not exist in %s", name, s.namespace)
	}
	if err != nil {
		return nil, fmt.Errorf("reading CronJob %s: %w", name, err)
	}
	return cron, nil
}

func (s *ScrapeJobService) requestID() string {
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	return fmt.Sprintf("req-%s-%s", s.now().UTC().Format("20060102-150405"), hex.EncodeToString(suffix))
}

// buildJob copies the CronJob's job template, the way `kubectl create job
// --from=cronjob/...` does, then swaps in the plan's command.
func (s *ScrapeJobService) buildJob(cron *batchv1.CronJob, plan JobPlan, triggeredBy, name string) (*batchv1.Job, error) {
	spec := *cron.Spec.JobTemplate.Spec.DeepCopy()
	if len(spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("CronJob %s has no containers", cron.Name)
	}

	switch c := &spec.Template.Spec.Containers[0]; {
	case plan.ScraperCLI:
		if plan.GoOnly && !isGoScraper(c.Image) {
			return nil, invalid("CronJob %s runs the Node scraper (%s), which has no %s sync: switch it to the anime-scraper-go image first", cron.Name, c.Image, plan.Kind)
		}
		if len(plan.Steps) > 0 {
			c.Command, c.Args = scraperScript(c.Image, plan.Steps)
		} else {
			c.Command, c.Args = scraperCommand(c.Image, plan.Args)
		}
	case plan.ExtraArgs != nil:
		c.Args = append(append([]string{}, c.Args...), plan.ExtraArgs...)
	case plan.Command != nil:
		c.Command = plan.Command
		c.Args = plan.Args
	}
	setEnv(&spec.Template.Spec.Containers[0], envRun, name)

	// A failed manual run is reported, not retried: a re-run of a scrape that
	// takes hours is a decision, and the admin panel can make it.
	zero := int32(0)
	spec.BackoffLimit = &zero
	spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
	if spec.TTLSecondsAfterFinished == nil {
		ttl := defaultTTL
		spec.TTLSecondsAfterFinished = &ttl
	}

	labels := map[string]string{
		labelRun:  "true",
		labelKind: string(plan.Kind),
		labelBase: cron.Name,
	}
	if spec.Template.Labels == nil {
		spec.Template.Labels = map[string]string{}
	}
	for k, v := range labels {
		spec.Template.Labels[k] = v
	}
	if plan.Scraper {
		spec.Template.Labels[labelPod] = "true"
		spreadAcrossNodes(&spec.Template.Spec)
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: s.namespace,
			Labels:    labels,
			Annotations: map[string]string{
				annoSummary:     plan.Summary,
				annoTriggeredBy: triggeredBy,
				// What kubectl sets on a Job made from a CronJob.
				annoInstantiate: "manual",
			},
		},
		Spec: spec,
	}, nil
}

// spreadAcrossNodes keeps the pod off any node already running a scrape pod.
// Only MAL scrapes get it: tvdb-sync is a light API client.
// A scrape bursts several headless Chromiums with no CPU limit, so two on one
// worker fight over its cores. Required, not preferred: with three workers a
// fourth concurrent scrape waits Pending until one finishes, which is better
// than doubling up. Any affinity the CronJob's template has is kept.
func spreadAcrossNodes(spec *corev1.PodSpec) {
	if spec.Affinity == nil {
		spec.Affinity = &corev1.Affinity{}
	}
	if spec.Affinity.PodAntiAffinity == nil {
		spec.Affinity.PodAntiAffinity = &corev1.PodAntiAffinity{}
	}
	anti := spec.Affinity.PodAntiAffinity
	for _, term := range anti.RequiredDuringSchedulingIgnoredDuringExecution {
		if term.TopologyKey == corev1.LabelHostname && term.LabelSelector != nil &&
			term.LabelSelector.MatchLabels[labelPod] == "true" {
			return // the template already spreads them
		}
	}
	anti.RequiredDuringSchedulingIgnoredDuringExecution = append(anti.RequiredDuringSchedulingIgnoredDuringExecution,
		corev1.PodAffinityTerm{
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{labelPod: "true"}},
			TopologyKey:   corev1.LabelHostname,
		})
}

// setEnv sets one plain env var on the container, replacing any entry of
// that name -- including the CronJob's downward-API one, which would name the
// CronJob's own Job rather than this one.
func setEnv(c *corev1.Container, name, value string) {
	for i := range c.Env {
		if c.Env[i].Name == name {
			c.Env[i] = corev1.EnvVar{Name: name, Value: value}
			return
		}
	}
	c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
}

func (s *ScrapeJobService) jobName(kind Kind) string {
	suffix := make([]byte, 2)
	_, _ = rand.Read(suffix)
	return fmt.Sprintf("scrape-%s-%s-%s", kind, s.now().UTC().Format("20060102-150405"), hex.EncodeToString(suffix))
}

// apiSyncs are the kinds that call a source's API rather than load MAL
// pages, with the name their busy error uses.
var apiSyncs = map[Kind]string{
	KindTVDB:         "TheTVDB",
	KindAniList:      "AniList",
	KindMangaDex:     "MangaDex",
	KindMangaUpdates: "MangaUpdates",
}

// syncCronJob is the CronJob that runs kind's sync on a schedule, if any.
func (c Catalogue) syncCronJob(kind Kind) string {
	switch kind {
	case KindTVDB:
		return c.TVDBCronJob
	case KindAniList:
		return c.AniListCronJob
	}
	return ""
}

// apiSync is the API sync a plan runs: its own kind, or, for a CronJob run
// as-is, the sync that CronJob runs on a schedule.
func (c Catalogue) apiSync(plan JobPlan) (Kind, bool) {
	if _, ok := apiSyncs[plan.Kind]; ok {
		return plan.Kind, true
	}
	if plan.Kind == KindCronJob {
		for k := range apiSyncs {
			if cron := c.syncCronJob(k); cron != "" && cron == plan.BaseCronJob {
				return k, true
			}
		}
	}
	return "", false
}

// isSyncJob is true for a Job that runs kind's sync: a run of that kind,
// or a Job of the sync's own CronJob, scheduled or started as-is.
func (s *ScrapeJobService) isSyncJob(kind Kind, job batchv1.Job) bool {
	if job.Labels[labelRun] == "true" && Kind(job.Labels[labelKind]) == kind {
		return true
	}
	cron := s.catalogue.syncCronJob(kind)
	return cron != "" && (job.Labels[labelBase] == cron || owningCronJob(job) == cron)
}

// checkNotBusy refuses a second MAL scrape, and a second sync from the same
// API: two syncs would each spend the whole of that API's request budget
// (MangaDex bans IPs that keep going through 429s).
func (s *ScrapeJobService) checkNotBusy(ctx context.Context, plan JobPlan) error {
	return s.checkAllNotBusy(ctx, []JobPlan{plan})
}

// checkAllNotBusy is checkNotBusy for several plans, from one Job list.
func (s *ScrapeJobService) checkAllNotBusy(ctx context.Context, plans []JobPlan) error {
	type rule struct {
		what  string
		match func(batchv1.Job) bool
	}
	var rules []rule
	for _, plan := range plans {
		if plan.Scraper {
			rules = append(rules, rule{"", s.isScraperJob})
		} else if kind, ok := s.catalogue.apiSync(plan); ok {
			rules = append(rules, rule{apiSyncs[kind] + " sync ", func(job batchv1.Job) bool { return s.isSyncJob(kind, job) }})
		}
	}
	if len(rules) == 0 {
		return nil
	}
	jobs, err := s.client.BatchV1().Jobs(s.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing Jobs: %w", err)
	}
	for _, r := range rules {
		for _, job := range jobs.Items {
			if finished, _ := jobFinished(job); finished || !r.match(job) {
				continue
			}
			return fmt.Errorf("%w: %s%s", ErrBusy, r.what, job.Name)
		}
	}
	return nil
}

func (s *ScrapeJobService) isScraperJob(job batchv1.Job) bool {
	if job.Labels[labelRun] == "true" {
		kind := Kind(job.Labels[labelKind])
		if _, api := apiSyncs[kind]; api {
			return false // an API client: it does not load MAL pages
		}
		if kind != KindCronJob {
			return true
		}
		return s.catalogue.isScraperCronJob(job.Labels[labelBase])
	}
	return s.catalogue.isScraperCronJob(owningCronJob(job))
}

// List returns the most recent runs, manual and scheduled, newest first.
func (s *ScrapeJobService) List(ctx context.Context, limit int) ([]Run, error) {
	if limit <= 0 || limit > 200 {
		limit = defaultLimit
	}
	jobs, err := s.client.BatchV1().Jobs(s.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing Jobs: %w", err)
	}
	pods, err := s.client.CoreV1().Pods(s.namespace).List(ctx, metav1.ListOptions{LabelSelector: labelJobName})
	if err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}
	podsByJob := map[string][]corev1.Pod{}
	for _, p := range pods.Items {
		podsByJob[p.Labels[labelJobName]] = append(podsByJob[p.Labels[labelJobName]], p)
	}

	var runs []Run
	for _, job := range jobs.Items {
		if !s.isTracked(job) {
			continue
		}
		runs = append(runs, s.toRun(job, newestPod(podsByJob[job.Name])))
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
	if len(runs) > limit {
		runs = runs[:limit]
	}
	return runs, nil
}

// isTracked is true for Jobs this service started and for those the known
// CronJobs started on schedule.
func (s *ScrapeJobService) isTracked(job batchv1.Job) bool {
	if job.Labels[labelRun] == "true" {
		return true
	}
	owner := owningCronJob(job)
	if owner == "" {
		return false
	}
	if owner == s.catalogue.ScraperCronJob {
		return true
	}
	for _, name := range s.catalogue.RunnableCronJobs {
		if name == owner {
			return true
		}
	}
	return false
}

// Get returns one run.
func (s *ScrapeJobService) Get(ctx context.Context, name string) (*Run, error) {
	job, err := s.trackedJob(ctx, name)
	if err != nil {
		return nil, err
	}
	pod, err := s.latestPod(ctx, name)
	if err != nil {
		return nil, err
	}
	run := s.toRun(*job, pod)
	return &run, nil
}

// Cancel deletes the run's Job and its pod. The run leaves the list with it.
func (s *ScrapeJobService) Cancel(ctx context.Context, name string) error {
	if _, err := s.trackedJob(ctx, name); err != nil {
		return err
	}
	policy := metav1.DeletePropagationBackground
	err := s.client.BatchV1().Jobs(s.namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy})
	if apierrors.IsNotFound(err) {
		return ErrNotFound
	}
	return err
}

func (s *ScrapeJobService) trackedJob(ctx context.Context, name string) (*batchv1.Job, error) {
	job, err := s.client.BatchV1().Jobs(s.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading Job %s: %w", name, err)
	}
	// Only scrape Jobs: this must not become a way to read any pod's logs.
	if !s.isTracked(*job) {
		return nil, ErrNotFound
	}
	return job, nil
}

// StreamLogs sends the run's output to emit: first the last opts.Tail lines,
// then, with opts.Follow, new lines as the scraper writes them, and finally
// an EventEnd carrying the run's state. It returns when the run's pod stops,
// ctx is cancelled, or emit fails.
func (s *ScrapeJobService) StreamLogs(ctx context.Context, name string, opts LogOptions, emit func(Event) error) error {
	job, err := s.trackedJob(ctx, name)
	if err != nil {
		return err
	}
	container := ""
	if cs := job.Spec.Template.Spec.Containers; len(cs) > 0 {
		container = cs[0].Name
	}

	pod, err := s.waitForPod(ctx, name, opts.Follow, emit)
	if err != nil {
		return err
	}

	if pod != nil {
		tail := int64(defaultTail)
		if opts.Tail > 0 {
			tail = int64(min(opts.Tail, maxTail))
		}
		follow := opts.Follow && pod.Status.Phase == corev1.PodRunning
		stream, err := s.client.CoreV1().Pods(s.namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
			Container: container,
			Follow:    follow,
			TailLines: &tail,
		}).Stream(ctx)
		if err != nil {
			if err := emit(Event{Type: EventStatus, Data: "logs unavailable: " + err.Error()}); err != nil {
				return err
			}
		} else {
			err := copyLines(stream, emit)
			_ = stream.Close()
			if err != nil && ctx.Err() == nil {
				return err
			}
		}
	}

	if ctx.Err() != nil {
		return nil
	}
	run, err := s.settledRun(ctx, name, opts.Follow)
	if err != nil {
		return err
	}
	return emit(Event{Type: EventEnd, Run: run})
}

// settledRun returns the run's state. When following, the log stream closes as
// the container exits, a moment before the Job controller marks the Job
// finished, so it waits briefly for that rather than report "running".
func (s *ScrapeJobService) settledRun(ctx context.Context, name string, follow bool) (*Run, error) {
	deadline := s.now().Add(s.settleTimeout)
	for {
		run, err := s.Get(ctx, name)
		if err != nil || !follow || run.Status == StatusSucceeded || run.Status == StatusFailed || !s.now().Before(deadline) {
			return run, err
		}
		select {
		case <-ctx.Done():
			return run, nil
		case <-time.After(s.pollPeriod):
		}
	}
}

// waitForPod returns the run's pod once it has started (or finished). Without
// follow it returns whatever exists now, possibly nil.
func (s *ScrapeJobService) waitForPod(ctx context.Context, name string, follow bool, emit func(Event) error) (*corev1.Pod, error) {
	lastStatus := ""
	for {
		pod, err := s.latestPod(ctx, name)
		if err != nil {
			return nil, err
		}
		if pod != nil && (pod.Status.Phase != corev1.PodPending) {
			return pod, nil
		}
		if !follow {
			return pod, nil
		}

		job, err := s.trackedJob(ctx, name)
		if err != nil {
			return nil, err
		}
		if finished, _ := jobFinished(*job); finished {
			return pod, nil
		}

		status := "waiting for the pod to be scheduled"
		if pod != nil {
			status = "waiting for the pod to start"
			if reason := waitingReason(*pod); reason != "" {
				status += ": " + reason
			}
		}
		if status != lastStatus {
			if err := emit(Event{Type: EventStatus, Data: status}); err != nil {
				return nil, err
			}
			lastStatus = status
		}

		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(s.pollPeriod):
		}
	}
}

func (s *ScrapeJobService) latestPod(ctx context.Context, jobName string) (*corev1.Pod, error) {
	pods, err := s.client.CoreV1().Pods(s.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelJobName + "=" + jobName,
	})
	if err != nil {
		return nil, fmt.Errorf("listing pods for %s: %w", jobName, err)
	}
	return newestPod(pods.Items), nil
}

func copyLines(r io.Reader, emit func(Event) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxLogLine)
	for scanner.Scan() {
		if err := emit(Event{Type: EventLog, Data: scanner.Text()}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *ScrapeJobService) toRun(job batchv1.Job, pod *corev1.Pod) Run {
	run := Run{
		Name:            job.Name,
		Kind:            job.Labels[labelKind],
		Summary:         job.Annotations[annoSummary],
		CronJob:         job.Labels[labelBase],
		Request:         job.Labels[labelRequest],
		TriggeredBy:     job.Annotations[annoTriggeredBy],
		CreatedAt:       job.CreationTimestamp.Time,
		Status:          StatusPending,
		ReportsProgress: reportsProgress(job.Spec.Template.Spec, s.catalogue.ProgressConfigMaps),
	}
	if run.CronJob == "" {
		run.CronJob = owningCronJob(job)
		run.Kind = string(KindCronJob)
		if job.Annotations[annoInstantiate] == "manual" {
			// `kubectl create job --from=cronjob/...`: a run of the CronJob,
			// but not one its schedule started.
			run.Summary = "Manual run"
			if run.CronJob != "" {
				run.Summary += " of " + run.CronJob
			}
			if run.TriggeredBy == "" {
				run.TriggeredBy = triggeredByKubectl
			}
		} else {
			run.Scheduled = true
			run.Summary = "Scheduled run"
			if run.CronJob != "" {
				run.Summary += " of " + run.CronJob
			}
		}
	}
	if cs := job.Spec.Template.Spec.Containers; len(cs) > 0 {
		run.Command = append(append([]string{}, cs[0].Command...), cs[0].Args...)
	}

	finished, failed := jobFinished(job)
	switch {
	case finished && failed:
		run.Status = StatusFailed
		run.Reason = failureReason(job)
	case finished:
		run.Status = StatusSucceeded
	case job.Status.Active > 0 && pod != nil && pod.Status.Phase == corev1.PodRunning:
		run.Status = StatusRunning
	}
	if run.Status == StatusPending && pod != nil {
		run.Reason = waitingReason(*pod)
	}
	if job.Status.CompletionTime != nil {
		t := job.Status.CompletionTime.Time
		run.FinishedAt = &t
	} else if finished {
		for _, c := range job.Status.Conditions {
			if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
				t := c.LastTransitionTime.Time
				run.FinishedAt = &t
			}
		}
	}
	if pod != nil {
		run.Pod = pod.Name
	}
	return run
}

func jobFinished(job batchv1.Job) (finished bool, failed bool) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return true, false
		case batchv1.JobFailed:
			return true, true
		}
	}
	return false, false
}

func failureReason(job batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return strings.TrimSpace(c.Reason + ": " + c.Message)
		}
	}
	return ""
}

// waitingReason explains a pod that has not started, e.g. ImagePullBackOff.
func waitingReason(pod corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" && cs.State.Waiting.Reason != "ContainerCreating" {
			return cs.State.Waiting.Reason
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason != "" {
			return c.Reason
		}
	}
	return ""
}

// reportsProgress is true when a container of the pod has what the scraper
// needs to send progress events: SCRAPE_RUN and NATSURL. SCRAPE_RUN is what
// sets the runs apart -- the scrape CronJobs all get NATSURL from their
// ConfigMap, but only those that set SCRAPE_RUN report.
//
// A variable counts as set when the container's env sets it, or, failing
// that, when an envFrom source known to carry it does: a ConfigMap, taken
// whole (no prefix), named in knownByVar. This service has no right to read
// ConfigMaps or Secrets, so it goes by what it is told they hold. No
// ConfigMap is known to carry SCRAPE_RUN: it names the run, so it is set per
// Job, in env.
func reportsProgress(spec corev1.PodSpec, natsConfigMaps []string) bool {
	known := map[string][]string{envNats: natsConfigMaps}
	for _, c := range spec.Containers {
		if varSet(c, envRun, known[envRun]) && varSet(c, envNats, known[envNats]) {
			return true
		}
	}
	return false
}

// varSet reports whether name is set on the container, from env or from a
// known ConfigMap (see reportsProgress). env wins over envFrom, as it does
// in the pod.
func varSet(c corev1.Container, name string, configMaps []string) bool {
	if set, listed := envOf(c, name); listed {
		return set
	}
	for _, src := range c.EnvFrom {
		if src.ConfigMapRef == nil || src.Prefix != "" {
			continue
		}
		for _, cm := range configMaps {
			if src.ConfigMapRef.Name == cm {
				return true
			}
		}
	}
	return false
}

// envOf reports whether the container's env sets name to something (a value
// or a reference), and whether it lists name at all. The last entry of a
// name wins, as it does in the pod.
func envOf(c corev1.Container, name string) (set bool, listed bool) {
	for _, e := range c.Env {
		if e.Name == name {
			set, listed = e.Value != "" || e.ValueFrom != nil, true
		}
	}
	return set, listed
}

func owningCronJob(job batchv1.Job) string {
	for _, ref := range job.OwnerReferences {
		if ref.Kind == "CronJob" {
			return ref.Name
		}
	}
	return ""
}

func newestPod(pods []corev1.Pod) *corev1.Pod {
	var newest *corev1.Pod
	for i := range pods {
		if newest == nil || pods[i].CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = &pods[i]
		}
	}
	return newest
}
