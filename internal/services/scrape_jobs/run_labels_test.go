package scrape_jobs

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// kubectlJob is a Job made with `kubectl create job --from=cronjob/<cron>`:
// owned by the CronJob, marked manual, with none of this service's labels.
func kubectlJob(name, cron string, created time.Time) *batchv1.Job {
	job := scheduledJob(name, cron, created)
	job.Annotations = map[string]string{annoInstantiate: "manual"}
	return job
}

func TestKubectlRunOfACronJobIsManual(t *testing.T) {
	svc, _ := newService(
		kubectlJob("anime-scraper-anilist-all-20261213", "anime-scraper-anilist-sync", clock.Add(-time.Hour)),
		scheduledJob("tvdb-sync-1", "tvdb-sync", clock.Add(-2*time.Hour), complete()),
	)
	runs, err := svc.List(context.Background(), 0)
	require.NoError(t, err)
	require.Len(t, runs, 2)

	manual := runs[0]
	assert.Equal(t, "anime-scraper-anilist-all-20261213", manual.Name)
	assert.False(t, manual.Scheduled)
	assert.Equal(t, "Manual run of anime-scraper-anilist-sync", manual.Summary)
	assert.Equal(t, "kubectl", manual.TriggeredBy)
	assert.Equal(t, "anime-scraper-anilist-sync", manual.CronJob)
	assert.Equal(t, string(KindCronJob), manual.Kind)

	scheduled := runs[1]
	assert.True(t, scheduled.Scheduled)
	assert.Equal(t, "Scheduled run of tvdb-sync", scheduled.Summary)
	assert.Empty(t, scheduled.TriggeredBy)
}

func TestKubectlRunKeepsANamedTrigger(t *testing.T) {
	job := kubectlJob("j", "tvdb-sync", clock)
	job.Annotations[annoTriggeredBy] = "alice"
	svc, _ := newService()
	run := svc.toRun(*job, nil)
	assert.False(t, run.Scheduled)
	assert.Equal(t, "alice", run.TriggeredBy)
}

func TestTriggeredRunsAreNotRelabelled(t *testing.T) {
	// Trigger's Jobs carry the manual annotation too, and their own summary.
	svc, _ := newService(cronJob("anime-scraper", "x"))
	run, err := svc.Trigger(context.Background(), TriggerRequest{Kind: KindYear, Year: 2026}, "alice")
	require.NoError(t, err)
	assert.Equal(t, "Year 2026", run.Summary)
	assert.Equal(t, "alice", run.TriggeredBy)
	assert.False(t, run.Scheduled)
	assert.False(t, run.ReportsProgress, "the test CronJob has no NATSURL")

	cron := cronJob("anime-scraper", "x")
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env = append(cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env, corev1.EnvVar{Name: envNats, Value: "nats://nats:4222"})
	svc, _ = newService(cron)
	run, err = svc.Trigger(context.Background(), TriggerRequest{Kind: KindYear, Year: 2026}, "alice")
	require.NoError(t, err)
	assert.True(t, run.ReportsProgress, "Trigger sets SCRAPE_RUN")
}

func TestReportsProgress(t *testing.T) {
	known := []string{"anime-scraper-configmap"}
	runRef := corev1.EnvVar{Name: envRun, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['batch.kubernetes.io/job-name']"}}}
	cm := func(name, prefix string) corev1.EnvFromSource {
		return corev1.EnvFromSource{Prefix: prefix, ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}
	}
	secret := corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "anime-scraper-configmap"}}}
	nats := corev1.EnvVar{Name: envNats, Value: "nats://nats:4222"}
	cases := []struct {
		name string
		c    corev1.Container
		want bool
	}{
		{"both set in env", corev1.Container{Env: []corev1.EnvVar{{Name: envRun, Value: "r"}, nats}}, true},
		{"run by reference, NATSURL from a known ConfigMap", corev1.Container{Env: []corev1.EnvVar{runRef}, EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "")}}, true},
		{"NATSURL from a secret reference in env", corev1.Container{Env: []corev1.EnvVar{{Name: envRun, Value: "r"}, {Name: envNats, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{Key: "url"}}}}}, true},
		{"unknown ConfigMap", corev1.Container{Env: []corev1.EnvVar{runRef}, EnvFrom: []corev1.EnvFromSource{cm("tvdb-sync-configmap", "")}}, false},
		{"known ConfigMap under a prefix", corev1.Container{Env: []corev1.EnvVar{runRef}, EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "SCRAPER_")}}, false},
		{"a Secret, even one of a known name", corev1.Container{Env: []corev1.EnvVar{runRef}, EnvFrom: []corev1.EnvFromSource{secret}}, false},
		{"no SCRAPE_RUN (an old kubectl run)", corev1.Container{EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "")}}, false},
		{"SCRAPE_RUN is not taken from a NATSURL ConfigMap", corev1.Container{Env: []corev1.EnvVar{nats}, EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "")}}, false},
		{"empty SCRAPE_RUN", corev1.Container{Env: []corev1.EnvVar{{Name: envRun}}, EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "")}}, false},
		{"no NATSURL anywhere", corev1.Container{Env: []corev1.EnvVar{{Name: envRun, Value: "r"}}}, false},
		{"NATSURL blanked over the ConfigMap", corev1.Container{Env: []corev1.EnvVar{{Name: envRun, Value: "r"}, {Name: envNats}}, EnvFrom: []corev1.EnvFromSource{cm("anime-scraper-configmap", "")}}, false},
		{"last NATSURL wins: blanked", corev1.Container{Env: []corev1.EnvVar{{Name: envRun, Value: "r"}, nats, {Name: envNats}}}, false},
		{"last SCRAPE_RUN wins: set", corev1.Container{Env: []corev1.EnvVar{{Name: envRun}, {Name: envRun, Value: "r"}, nats}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, reportsProgress(corev1.PodSpec{Containers: []corev1.Container{tc.c}}, known))
		})
	}
	assert.True(t, reportsProgress(corev1.PodSpec{Containers: []corev1.Container{{Name: "sidecar"}, cases[0].c}}, nil), "any container")
}

func TestManualRunWithoutACronJob(t *testing.T) {
	job := kubectlJob("orphan", "x", clock)
	job.OwnerReferences = nil
	job.Labels = map[string]string{labelRun: "true"}
	svc, _ := newService()
	run := svc.toRun(*job, nil)
	assert.Equal(t, "Manual run", run.Summary)
	assert.False(t, run.Scheduled)

	job.Annotations = nil
	assert.Equal(t, "Scheduled run", svc.toRun(*job, nil).Summary)
}

func TestRunsSayWhetherTheyReportProgress(t *testing.T) {
	silent := kubectlJob("old", "tvdb-sync", clock)
	silent.Spec.Template.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "anime-scraper-anilist-sync-configmap"}}}}
	svc, _ := newService()
	assert.False(t, svc.toRun(*silent, nil).ReportsProgress)

	reporting := kubectlJob("new", "tvdb-sync", clock)
	reporting.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: envRun, Value: "new"}}
	reporting.Spec.Template.Spec.Containers[0].EnvFrom = silent.Spec.Template.Spec.Containers[0].EnvFrom
	assert.True(t, svc.toRun(*reporting, nil).ReportsProgress, "NATSURL from a ConfigMap the catalogue names")
}
