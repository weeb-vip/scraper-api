package scrape_jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const ns = "weeb"

var clock = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func cronJob(name, command string) *batchv1.CronJob {
	ttl := int32(172800)
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: batchv1.CronJobSpec{
			Schedule: "0 0 * * 1",
			JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
				TTLSecondsAfterFinished: &ttl,
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": name}},
					Spec: corev1.PodSpec{
						RestartPolicy: corev1.RestartPolicyOnFailure,
						Containers: []corev1.Container{{
							Name:    name,
							Image:   "harbor.floret.dev/weeb-vip/anime_scraper:1.25.0",
							Command: []string{"sh"},
							Args:    []string{"-c", command},
							Env:     []corev1.EnvVar{{Name: "PGHOST", Value: "myanimelist-postgres.weeb.svc.cluster.local"}},
						}},
					},
				},
			}},
		},
	}
}

// scheduledJob is a Job the CronJob controller started.
func scheduledJob(name, cron string, created time.Time, conds ...batchv1.JobCondition) *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			CreationTimestamp: metav1.NewTime(created),
			OwnerReferences:   []metav1.OwnerReference{{Kind: "CronJob", Name: cron}},
		},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: cron, Command: []string{"./main"}, Args: []string{"sync"}}},
		}}},
		Status: batchv1.JobStatus{Conditions: conds},
	}
}

func pod(name, job string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			Labels:            map[string]string{labelJobName: job},
			CreationTimestamp: metav1.NewTime(clock),
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func complete() batchv1.JobCondition {
	return batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}
}

func newService(objs ...runtime.Object) (*ScrapeJobService, *fake.Clientset) {
	client := fake.NewSimpleClientset(objs...)
	// The API server stamps creation times; the fake does not.
	client.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		job.CreationTimestamp = metav1.NewTime(clock)
		return false, nil, nil
	})
	svc := NewScrapeJobService(client, ns, testCatalogue()).(*ScrapeJobService)
	svc.now = func() time.Time { return clock }
	svc.pollPeriod = time.Millisecond
	svc.settleTimeout = 0
	return svc, client
}

func TestTriggerRunsTheGoScraperFromItsImage(t *testing.T) {
	cron := cronJob("anime-scraper", "anime-scraper scrape new")
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image = "harbor.floret.dev/weeb-vip/anime-scraper-go:1.0.0"
	svc, client := newService(cron)
	ctx := context.Background()

	run, err := svc.Trigger(ctx, TriggerRequest{Kind: KindSeasonal, Season: "WINTER", Year: 2027}, "admin@example.com")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	c := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, []string{"/sbin/tini", "--", "anime-scraper"}, c.Command)
	assert.Equal(t, []string{"seasonal", "--season", "WINTER_2027", "--headless", "--limit", "1"}, c.Args)
	assert.Equal(t, []string{"/sbin/tini", "--", "anime-scraper", "seasonal", "--season", "WINTER_2027", "--headless", "--limit", "1"}, run.Command)
}

func TestTriggerCopiesTheCronJobAndSwapsTheCommand(t *testing.T) {
	svc, client := newService(cronJob("anime-scraper", "node /usr/src/app/main.js scrape new"))
	ctx := context.Background()

	run, err := svc.Trigger(ctx, TriggerRequest{Kind: KindSeasonal, Season: "WINTER", Year: 2027}, "admin@example.com")
	require.NoError(t, err)
	assert.Regexp(t, `^scrape-seasonal-20261212-100000-[0-9a-f]{4}$`, run.Name)
	assert.Equal(t, "Season WINTER_2027", run.Summary)
	assert.Equal(t, "admin@example.com", run.TriggeredBy)
	assert.Equal(t, StatusPending, run.Status)
	assert.False(t, run.Scheduled)

	job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	c := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, "harbor.floret.dev/weeb-vip/anime_scraper:1.25.0", c.Image, "image comes from the CronJob")
	assert.Equal(t, "myanimelist-postgres.weeb.svc.cluster.local", c.Env[0].Value, "env comes from the CronJob")
	assert.Equal(t, []string{"node"}, c.Command)
	assert.Equal(t, []string{"/usr/src/app/main.js", "seasonal", "--season", "WINTER_2027", "--headless", "--limit", "1"}, c.Args)
	assert.Equal(t, corev1.RestartPolicyNever, job.Spec.Template.Spec.RestartPolicy)
	assert.Equal(t, int32(0), *job.Spec.BackoffLimit)
	assert.Equal(t, int32(172800), *job.Spec.TTLSecondsAfterFinished)
	assert.Equal(t, "true", job.Spec.Template.Labels[labelRun])
	assert.Equal(t, "anime-scraper", job.Spec.Template.Labels["app.kubernetes.io/name"], "keeps the template's labels")
	assert.Empty(t, job.OwnerReferences, "not owned by the CronJob, so its history limit cannot prune it")

	cron, err := client.BatchV1().CronJobs(ns).Get(ctx, "anime-scraper", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"sh"}, cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command, "CronJob untouched")
}

func TestTriggerCronJobKeepsItsCommand(t *testing.T) {
	svc, client := newService(cronJob("tvdb-sync", "./main sync"))
	run, err := svc.Trigger(context.Background(), TriggerRequest{Kind: KindCronJob, CronJob: "tvdb-sync"}, "a")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(context.Background(), run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"sh"}, job.Spec.Template.Spec.Containers[0].Command)
	assert.Equal(t, "tvdb-sync", run.CronJob)
}

func TestTriggerRefusesASecondScrape(t *testing.T) {
	running := scheduledJob("anime-scraper-123", "anime-scraper", clock)
	svc, _ := newService(cronJob("anime-scraper", "x"), cronJob("tvdb-sync", "y"), running)
	ctx := context.Background()

	_, err := svc.Trigger(ctx, TriggerRequest{Kind: KindManga, Scope: ScopeAll}, "a")
	assert.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "anime-scraper-123")

	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindManga, Scope: ScopeAll, Force: true}, "a")
	assert.NoError(t, err, "force starts it anyway")

	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindCronJob, CronJob: "tvdb-sync"}, "a")
	assert.NoError(t, err, "tvdb-sync does not crawl MAL, so it is not blocked")
}

func TestTriggerAllowedOnceTheOtherScrapeFinished(t *testing.T) {
	done := scheduledJob("anime-scraper-123", "anime-scraper", clock, complete())
	svc, _ := newService(cronJob("anime-scraper", "x"), done)
	_, err := svc.Trigger(context.Background(), TriggerRequest{Kind: KindManga, Scope: ScopeAll}, "a")
	assert.NoError(t, err)
}

func TestTriggerInvalidCreatesNothing(t *testing.T) {
	svc, client := newService(cronJob("anime-scraper", "x"))
	_, err := svc.Trigger(context.Background(), TriggerRequest{Kind: KindSeasonal, Season: "NOPE"}, "a")
	assert.ErrorIs(t, err, ErrInvalidTrigger)
	jobs, _ := client.BatchV1().Jobs(ns).List(context.Background(), metav1.ListOptions{})
	assert.Empty(t, jobs.Items)
}

func TestListShowsManualAndScheduledRunsOnly(t *testing.T) {
	svc, _ := newService(
		cronJob("anime-scraper", "x"),
		scheduledJob("tvdb-sync-1", "tvdb-sync", clock.Add(-2*time.Hour), complete()),
		scheduledJob("unrelated-1", "nats-stream-retention", clock.Add(-time.Hour), complete()),
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migration", Namespace: ns}},
		pod("tvdb-sync-1-abc", "tvdb-sync-1", corev1.PodSucceeded),
	)
	ctx := context.Background()
	_, err := svc.Trigger(ctx, TriggerRequest{Kind: KindYear, Year: 2026}, "a")
	require.NoError(t, err)

	runs, err := svc.List(ctx, 0)
	require.NoError(t, err)
	require.Len(t, runs, 2)
	assert.Equal(t, "Year 2026", runs[0].Summary, "newest first")
	assert.Equal(t, "tvdb-sync-1", runs[1].Name)
	assert.True(t, runs[1].Scheduled)
	assert.Equal(t, StatusSucceeded, runs[1].Status)
	assert.Equal(t, "tvdb-sync-1-abc", runs[1].Pod)
	assert.Equal(t, []string{"./main", "sync"}, runs[1].Command)
}

func TestStatusFromJobAndPod(t *testing.T) {
	failed := scheduledJob("j", "anime-scraper", clock, batchv1.JobCondition{
		Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit",
	})
	svc, _ := newService()
	run := svc.toRun(*failed, nil)
	assert.Equal(t, StatusFailed, run.Status)
	assert.Equal(t, "BackoffLimitExceeded: Job has reached the specified backoff limit", run.Reason)

	active := scheduledJob("j", "anime-scraper", clock)
	active.Status.Active = 1
	assert.Equal(t, StatusRunning, svc.toRun(*active, pod("p", "j", corev1.PodRunning)).Status)

	pending := pod("p", "j", corev1.PodPending)
	pending.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"},
	}}}
	run = svc.toRun(*active, pending)
	assert.Equal(t, StatusPending, run.Status)
	assert.Equal(t, "ImagePullBackOff", run.Reason)
}

func TestGetAndCancelOnlyTouchScrapeJobs(t *testing.T) {
	svc, client := newService(
		cronJob("anime-scraper", "x"),
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migration", Namespace: ns}},
	)
	ctx := context.Background()

	_, err := svc.Get(ctx, "migration")
	assert.ErrorIs(t, err, ErrNotFound, "other Jobs are invisible")
	assert.ErrorIs(t, svc.Cancel(ctx, "migration"), ErrNotFound)
	_, err = client.BatchV1().Jobs(ns).Get(ctx, "migration", metav1.GetOptions{})
	assert.NoError(t, err, "and are not deleted")

	run, err := svc.Trigger(ctx, TriggerRequest{Kind: KindManga, Scope: ScopeAll}, "a")
	require.NoError(t, err)
	require.NoError(t, svc.Cancel(ctx, run.Name))
	_, err = svc.Get(ctx, run.Name)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, svc.Cancel(ctx, "nope"), ErrNotFound)
}

func collect(t *testing.T, svc *ScrapeJobService, name string, opts LogOptions) []Event {
	t.Helper()
	var events []Event
	err := svc.StreamLogs(context.Background(), name, opts, func(e Event) error {
		events = append(events, e)
		return nil
	})
	require.NoError(t, err)
	return events
}

func TestStreamLogsOfAFinishedRun(t *testing.T) {
	svc, _ := newService(
		scheduledJob("tvdb-sync-1", "tvdb-sync", clock, complete()),
		pod("tvdb-sync-1-abc", "tvdb-sync-1", corev1.PodSucceeded),
	)
	events := collect(t, svc, "tvdb-sync-1", LogOptions{Follow: true})
	require.Len(t, events, 2)
	assert.Equal(t, Event{Type: EventLog, Data: "fake logs"}, events[0], "the fake clientset's log body")
	assert.Equal(t, EventEnd, events[1].Type)
	assert.Equal(t, StatusSucceeded, events[1].Run.Status)
}

func TestStreamLogsWithoutAPodYet(t *testing.T) {
	svc, _ := newService(scheduledJob("tvdb-sync-1", "tvdb-sync", clock))
	events := collect(t, svc, "tvdb-sync-1", LogOptions{Follow: false})
	require.Len(t, events, 1)
	assert.Equal(t, EventEnd, events[0].Type)
	assert.Equal(t, StatusPending, events[0].Run.Status)
}

func TestStreamLogsWaitsForThePodToStart(t *testing.T) {
	p := pod("tvdb-sync-1-abc", "tvdb-sync-1", corev1.PodPending)
	svc, client := newService(scheduledJob("tvdb-sync-1", "tvdb-sync", clock), p)

	var events []Event
	err := svc.StreamLogs(context.Background(), "tvdb-sync-1", LogOptions{Follow: true}, func(e Event) error {
		events = append(events, e)
		if e.Type == EventStatus {
			// The pod starts while the stream waits.
			started := p.DeepCopy()
			started.Status.Phase = corev1.PodSucceeded
			_, err := client.CoreV1().Pods(ns).UpdateStatus(context.Background(), started, metav1.UpdateOptions{})
			require.NoError(t, err)
		}
		return nil
	})
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Equal(t, Event{Type: EventStatus, Data: "waiting for the pod to start"}, events[0])
	assert.Equal(t, EventLog, events[1].Type)
	assert.Equal(t, EventEnd, events[2].Type)
}

func TestStreamLogsRefusesOtherJobs(t *testing.T) {
	svc, _ := newService(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migration", Namespace: ns}})
	err := svc.StreamLogs(context.Background(), "migration", LogOptions{}, func(Event) error { return nil })
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestTriggerTellsTheScraperItsRunName(t *testing.T) {
	cron := cronJob("anime-scraper", "node /usr/src/app/main.js scrape new")
	// The CronJob names its own Job through the downward API; a Job made
	// from it must name itself instead.
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env = append(cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env,
		corev1.EnvVar{Name: envRun, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['batch.kubernetes.io/job-name']"}}})
	svc, client := newService(cron)
	ctx := context.Background()

	run, err := svc.Trigger(ctx, TriggerRequest{Kind: KindSeasonal, Season: "WINTER", Year: 2027}, "me")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	var found []corev1.EnvVar
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		if e.Name == envRun {
			found = append(found, e)
		}
	}
	assert.Equal(t, []corev1.EnvVar{{Name: envRun, Value: run.Name}}, found)
}

func TestTriggerKeepsScrapesOnSeparateNodes(t *testing.T) {
	cron := cronJob("anime-scraper", "node /usr/src/app/main.js scrape new")
	// An affinity the template already has is kept alongside ours.
	zone := corev1.PodAffinityTerm{
		LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}},
		TopologyKey:   "topology.kubernetes.io/zone",
	}
	cron.Spec.JobTemplate.Spec.Template.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{zone},
	}}
	svc, client := newService(cron)
	ctx := context.Background()

	run, err := svc.Trigger(ctx, TriggerRequest{Kind: KindSeasonal, Season: "WINTER", Year: 2027}, "me")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
	require.NoError(t, err)

	assert.Equal(t, "true", job.Spec.Template.Labels[labelPod])
	terms := job.Spec.Template.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	require.Len(t, terms, 2)
	assert.Equal(t, zone, terms[0])
	assert.Equal(t, corev1.LabelHostname, terms[1].TopologyKey)
	assert.Equal(t, map[string]string{labelPod: "true"}, terms[1].LabelSelector.MatchLabels)

	cronAfter, err := client.BatchV1().CronJobs(ns).Get(ctx, "anime-scraper", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Len(t, cronAfter.Spec.JobTemplate.Spec.Template.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, 1, "CronJob untouched")
}

func TestTriggerLeavesNonScraperJobsAnywhere(t *testing.T) {
	svc, client := newService(cronJob("tvdb-sync", "./main sync"))
	run, err := svc.Trigger(context.Background(), TriggerRequest{Kind: KindCronJob, CronJob: "tvdb-sync"}, "a")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(context.Background(), run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Nil(t, job.Spec.Template.Spec.Affinity)
	assert.Empty(t, job.Spec.Template.Labels[labelPod])
}

func TestSpreadAcrossNodesDoesNotDuplicate(t *testing.T) {
	spec := corev1.PodSpec{}
	spreadAcrossNodes(&spec)
	spreadAcrossNodes(&spec)
	assert.Len(t, spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, 1)
}

func goCronJob() *batchv1.CronJob {
	cron := cronJob("anime-scraper", "anime-scraper scrape new")
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Image = "harbor.floret.dev/weeb-vip/anime-scraper-go:1.0.0"
	return cron
}

var aniListSync = TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "WINTER", Year: 2027}

func TestTriggerAniListRunsTheGoScraper(t *testing.T) {
	svc, client := newService(goCronJob())
	ctx := context.Background()

	run, err := svc.Trigger(ctx, aniListSync, "admin@example.com")
	require.NoError(t, err)
	assert.Regexp(t, `^scrape-anilist-20261212-100000-[0-9a-f]{4}$`, run.Name)
	assert.Equal(t, "anilist", run.Kind)
	assert.Equal(t, "AniList · Winter 2027 anime", run.Summary)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
	require.NoError(t, err)
	c := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, []string{"/sbin/tini", "--", "anime-scraper"}, c.Command)
	assert.Equal(t, []string{"sync", "anilist", "--kind", "anime", "--season", "WINTER_2027"}, c.Args)
	assert.Contains(t, c.Env, corev1.EnvVar{Name: envRun, Value: run.Name}, "progress events go to the run's subject")
	assert.Empty(t, job.Spec.Template.Labels[labelPod], "an API client, not a Chromium scrape: no node spreading")
	assert.Nil(t, job.Spec.Template.Spec.Affinity)
}

func TestTriggerAniListRefusedOnTheNodeScraper(t *testing.T) {
	// The Node image, and a MAL scrape running: the refusal is the image's,
	// not a busy one the panel would offer to override.
	running := scheduledJob("anime-scraper-123", "anime-scraper", clock)
	svc, client := newService(cronJob("anime-scraper", "node /usr/src/app/main.js scrape new"), running)
	ctx := context.Background()

	_, err := svc.Trigger(ctx, aniListSync, "a")
	require.ErrorIs(t, err, ErrInvalidTrigger)
	assert.NotErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "Node scraper")
	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindAniList, Mode: AniListSeason, Season: "WINTER", Year: 2027, Force: true}, "a")
	assert.ErrorIs(t, err, ErrInvalidTrigger, "force does not help")
	jobs, _ := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	assert.Len(t, jobs.Items, 1, "nothing created")
}

func TestTriggerAniListOneAtATime(t *testing.T) {
	svc, _ := newService(goCronJob())
	ctx := context.Background()

	first, err := svc.Trigger(ctx, aniListSync, "a")
	require.NoError(t, err)

	_, err = svc.Trigger(ctx, aniListSync, "a")
	assert.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "AniList sync "+first.Name)

	forced := aniListSync
	forced.Force = true
	_, err = svc.Trigger(ctx, forced, "a")
	assert.NoError(t, err, "force starts it anyway")
}

func TestAniListSyncAndMALScrapeDoNotBlockEachOther(t *testing.T) {
	ctx := context.Background()

	svc, _ := newService(goCronJob())
	_, err := svc.Trigger(ctx, aniListSync, "a")
	require.NoError(t, err)
	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindManga, Scope: ScopeAll}, "a")
	assert.NoError(t, err, "a running AniList sync does not hold up a MAL scrape")

	svc, _ = newService(goCronJob(), scheduledJob("anime-scraper-123", "anime-scraper", clock))
	_, err = svc.Trigger(ctx, aniListSync, "a")
	assert.NoError(t, err, "nor does a running MAL scrape hold up an AniList sync")
}

func tvdbCronJob() *batchv1.CronJob {
	cron := cronJob("tvdb-sync", "")
	c := &cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	c.Image = "harbor.floret.dev/weeb-vip/scraper-api:1.20.0"
	c.Command, c.Args = []string{"./main"}, []string{"sync"}
	return cron
}

func TestRequestStartsOneLabelledRunPerSource(t *testing.T) {
	svc, client := newService(goCronJob())
	ctx := context.Background()

	res, err := svc.Request(ctx, ScrapeRequest{
		Media:   MediaAnime,
		Scope:   ScopeRequest{Type: TitlesSeason, Season: "WINTER", Year: 2027},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "anilist"}},
	}, "admin@example.com")
	require.NoError(t, err)
	assert.Regexp(t, `^req-20261212-100000-[0-9a-f]{6}$`, res.ID)
	require.Len(t, res.Runs, 2)
	assert.Equal(t, "seasonal", res.Runs[0].Kind)
	assert.Equal(t, "Anime · Winter 2027 · MyAnimeList", res.Runs[0].Summary)
	assert.Equal(t, "anilist", res.Runs[1].Kind)
	assert.Equal(t, "Anime · Winter 2027 · AniList", res.Runs[1].Summary)
	for _, run := range res.Runs {
		assert.Equal(t, res.ID, run.Request)
		assert.Equal(t, "admin@example.com", run.TriggeredBy)
		job, err := client.BatchV1().Jobs(ns).Get(ctx, run.Name, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, res.ID, job.Labels[labelRequest])
	}

	runs, err := svc.List(ctx, 10)
	require.NoError(t, err)
	require.Len(t, runs, 2)
	assert.Equal(t, res.ID, runs[0].Request, "the list knows the group")
}

func TestRequestStartsNothingWhenOneSourceIsBusy(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob(), scheduledJob("anime-scraper-123", "anime-scraper", clock))
	req := ScrapeRequest{
		Media:   MediaAnime,
		Scope:   ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "anilist"}, {ID: "mal"}},
	}
	_, err := svc.Request(ctx, req, "a")
	require.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "anime-scraper-123")
	jobs, _ := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	assert.Len(t, jobs.Items, 1, "the AniList run was not started either")

	req.Force = true
	res, err := svc.Request(ctx, req, "a")
	require.NoError(t, err)
	assert.Len(t, res.Runs, 2)
}

func TestRequestAPISyncsWaitOnlyForTheirOwnSource(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(goCronJob(), scheduledJob("anime-scraper-123", "anime-scraper", clock))
	manga := func(id string) ScrapeRequest {
		return ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog}, Sources: []SourceSelection{{ID: id}}}
	}
	first, err := svc.Request(ctx, manga("mangadex"), "a")
	require.NoError(t, err, "a MAL scrape does not hold up MangaDex")
	_, err = svc.Request(ctx, manga("mangaupdates"), "a")
	require.NoError(t, err, "nor does MangaDex hold up MangaUpdates")
	_, err = svc.Request(ctx, manga("mangadex"), "a")
	require.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "MangaDex sync "+first.Runs[0].Name)
}

func TestRequestMALEverythingCollectsThenScrapes(t *testing.T) {
	ctx := context.Background()
	req := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesAll}, Sources: []SourceSelection{{ID: "mal"}}}

	svc, client := newService(goCronJob())
	res, err := svc.Request(ctx, req, "a")
	require.NoError(t, err)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, res.Runs[0].Name, metav1.GetOptions{})
	require.NoError(t, err)
	c := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, []string{"/sbin/tini", "--", "/bin/sh", "-c"}, c.Command)
	assert.Equal(t, []string{"anime-scraper collect --site myanimelist --headless --limit 1 && " +
		"anime-scraper scrape --site myanimelist --headless --limit 1"}, c.Args)
	assert.Equal(t, "true", job.Spec.Template.Labels[labelPod], "a MAL scrape: spread across nodes")

	svc, client = newService(cronJob("anime-scraper", "node /usr/src/app/main.js scrape new"))
	res, err = svc.Request(ctx, req, "a")
	require.NoError(t, err)
	job, err = client.BatchV1().Jobs(ns).Get(ctx, res.Runs[0].Name, metav1.GetOptions{})
	require.NoError(t, err)
	c = job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, []string{"/bin/sh", "-c"}, c.Command)
	assert.Equal(t, []string{"node /usr/src/app/main.js collect --site myanimelist --headless --limit 1 && " +
		"node /usr/src/app/main.js scrape --site myanimelist --headless --limit 1"}, c.Args)
}

func TestShellJoinQuotes(t *testing.T) {
	assert.Equal(t, `a --x=1 'two words' 'it'\''s'`, shellJoin([]string{"a", "--x=1", "two words", "it's"}))
}

func TestRequestTVDBRunsItsCronJobWithItsArgs(t *testing.T) {
	ctx := context.Background()
	req := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "tvdb", Options: opts("deriveAll", true)}}}

	svc, client := newService(goCronJob(), tvdbCronJob())
	res, err := svc.Request(ctx, req, "a")
	require.NoError(t, err)
	assert.Equal(t, "tvdb", res.Runs[0].Kind)
	assert.Equal(t, "tvdb-sync", res.Runs[0].CronJob)
	job, err := client.BatchV1().Jobs(ns).Get(ctx, res.Runs[0].Name, metav1.GetOptions{})
	require.NoError(t, err)
	c := job.Spec.Template.Spec.Containers[0]
	assert.Equal(t, []string{"./main"}, c.Command)
	assert.Equal(t, []string{"sync", "--derive-all"}, c.Args)
	cron, _ := client.BatchV1().CronJobs(ns).Get(ctx, "tvdb-sync", metav1.GetOptions{})
	assert.Equal(t, []string{"sync"}, cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args, "CronJob untouched")

	svc, _ = newService(goCronJob(), tvdbCronJob(), scheduledJob("tvdb-sync-123", "tvdb-sync", clock))
	_, err = svc.Request(ctx, req, "a")
	require.ErrorIs(t, err, ErrBusy, "the nightly tvdb-sync is running")
	assert.Contains(t, err.Error(), "TheTVDB sync tvdb-sync-123")
}

func TestPreviewPlansWithoutStarting(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob())
	runs, err := svc.Preview(ctx, ScrapeRequest{
		Media:   MediaManga,
		Scope:   ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "mangaupdates", Options: opts("limit", 500)}},
	})
	require.NoError(t, err)
	require.Len(t, runs, 2)
	assert.Equal(t, PlannedRun{
		Source: "mal", Kind: "manga", Summary: "Manga · Titles we have · MyAnimeList",
		Command:   []string{"/sbin/tini", "--", "anime-scraper", "scrape", "manga", "--headless", "--limit", "1"},
		Note:      "Re-scrapes every manga page we have a link for: days of crawling.",
		Exclusive: true,
	}, runs[0])
	assert.Equal(t, []string{"/sbin/tini", "--", "anime-scraper", "sync", "mangaupdates", "--limit", "500"}, runs[1].Command)
	assert.False(t, runs[1].Exclusive)
	jobs, _ := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	assert.Empty(t, jobs.Items)

	_, err = svc.Preview(ctx, ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesSeason}, Sources: []SourceSelection{{ID: "anilist"}}})
	assert.ErrorIs(t, err, ErrInvalidTrigger)
}

func TestMissingCronJobIsTheRequestsFault(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob()) // no tvdb-sync
	req := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "tvdb"}}}
	_, err := svc.Request(ctx, req, "a")
	require.ErrorIs(t, err, ErrInvalidTrigger)
	assert.Contains(t, err.Error(), "CronJob tvdb-sync does not exist")
	jobs, _ := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	assert.Empty(t, jobs.Items, "nothing started")

	runs, err := svc.Preview(ctx, req)
	require.NoError(t, err, "the preview keeps the other plans")
	require.Len(t, runs, 2)
	assert.NotEmpty(t, runs[0].Command)
	assert.Empty(t, runs[0].Error)
	assert.Empty(t, runs[1].Command)
	assert.Equal(t, "CronJob tvdb-sync does not exist in "+ns, runs[1].Error)
	assert.Equal(t, "Anime · Titles we have · TheTVDB", runs[1].Summary)
}

func TestRequestUndoesAPartialStart(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob())
	creates := 0
	client.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		creates++
		if creates == 2 {
			return true, nil, apierrors.NewInternalError(errors.New("etcd is down"))
		}
		return false, nil, nil
	})
	_, err := svc.Request(ctx, ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "anilist"}}}, "a")
	var start *StartError
	require.ErrorAs(t, err, &start)
	assert.Equal(t, "AniList", start.Source)
	assert.Equal(t, 1, start.Deleted)
	assert.Empty(t, start.Kept)
	assert.Contains(t, err.Error(), "could not start the AniList run")
	assert.Contains(t, err.Error(), "the 1 run(s) it had started were removed")
	jobs, _ := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	assert.Empty(t, jobs.Items, "the MAL run was deleted")
	for _, a := range client.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok {
			assert.Equal(t, "jobs", d.GetResource().Resource)
		}
	}
}

func TestRequestNamesRunsItCouldNotUndo(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob())
	creates := 0
	client.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		creates++
		if creates == 3 {
			return true, nil, errors.New("quota exceeded")
		}
		return false, nil, nil
	})
	client.PrependReactor("delete", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if strings.HasPrefix(a.(k8stesting.DeleteAction).GetName(), "scrape-mangadex-") {
			return true, nil, errors.New("forbidden")
		}
		return false, nil, nil
	})
	_, err := svc.Request(ctx, ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mangadex"}, {ID: "anilist"}, {ID: "mangaupdates"}}}, "a")
	var start *StartError
	require.ErrorAs(t, err, &start)
	assert.Equal(t, "MangaUpdates", start.Source)
	assert.Equal(t, 1, start.Deleted)
	require.Len(t, start.Kept, 1)
	assert.Contains(t, err.Error(), "could not be removed: "+start.Kept[0])
}

func TestRequestChecksBusyWithOneList(t *testing.T) {
	ctx := context.Background()
	svc, client := newService(goCronJob(), tvdbCronJob())
	_, err := svc.Request(ctx, ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "anilist"}, {ID: "tvdb"}}}, "a")
	require.NoError(t, err)
	lists := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "list" && a.GetResource().Resource == "jobs" {
			lists++
		}
	}
	assert.Equal(t, 1, lists)
}

func anilistCronJob() *batchv1.CronJob {
	cron := goCronJob()
	cron.Name = "anime-scraper-anilist-sync"
	return cron
}

func TestSyncsWaitForTheirCronJobAndTheOtherWayRound(t *testing.T) {
	ctx := context.Background()
	tvdb := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesCatalog}, Sources: []SourceSelection{{ID: "tvdb"}}}
	anilist := ScrapeRequest{Media: MediaAnime, Scope: ScopeRequest{Type: TitlesAll}, Sources: []SourceSelection{{ID: "anilist"}}}

	// Running tvdb-sync as-is during a TheTVDB request.
	svc, _ := newService(goCronJob(), tvdbCronJob(), anilistCronJob())
	res, err := svc.Request(ctx, tvdb, "a")
	require.NoError(t, err)
	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindCronJob, CronJob: "tvdb-sync"}, "a")
	require.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "TheTVDB sync "+res.Runs[0].Name)

	// An AniList request, and the legacy AniList trigger, while the weekly
	// AniList CronJob's Job runs.
	svc, _ = newService(goCronJob(), anilistCronJob(), scheduledJob("anime-scraper-anilist-sync-29000000", "anime-scraper-anilist-sync", clock))
	_, err = svc.Request(ctx, anilist, "a")
	require.ErrorIs(t, err, ErrBusy)
	assert.Contains(t, err.Error(), "AniList sync anime-scraper-anilist-sync-29000000")
	_, err = svc.Trigger(ctx, aniListSync, "a")
	require.ErrorIs(t, err, ErrBusy)

	// Running the AniList CronJob as-is during an AniList request, and a
	// second as-is run while the first one runs.
	svc, _ = newService(goCronJob(), anilistCronJob())
	_, err = svc.Request(ctx, anilist, "a")
	require.NoError(t, err)
	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindCronJob, CronJob: "anime-scraper-anilist-sync"}, "a")
	require.ErrorIs(t, err, ErrBusy)

	svc, _ = newService(goCronJob(), anilistCronJob())
	_, err = svc.Trigger(ctx, TriggerRequest{Kind: KindCronJob, CronJob: "anime-scraper-anilist-sync"}, "a")
	require.NoError(t, err)
	_, err = svc.Request(ctx, anilist, "a")
	require.ErrorIs(t, err, ErrBusy, "a manual run of the CronJob counts too")

	// Other syncs and MAL are not held up by it.
	svc, _ = newService(goCronJob(), anilistCronJob(), scheduledJob("anime-scraper-anilist-sync-29000000", "anime-scraper-anilist-sync", clock))
	_, err = svc.Request(ctx, ScrapeRequest{Media: MediaManga, Scope: ScopeRequest{Type: TitlesCatalog},
		Sources: []SourceSelection{{ID: "mal"}, {ID: "mangadex"}}}, "a")
	assert.NoError(t, err)
}
