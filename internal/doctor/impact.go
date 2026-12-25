// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import "github.com/jobvm/cli/provider"

// impact tells what a FAIL and a WARN of a check mean for the jobs.
type impact struct{ fail, warn string }

// Texts for more than one check.
const (
	noJobs      = "No job can start until you correct this."
	startsLater = "Your jobs run, but some can start later."
	jobsGoOn    = "Your jobs run as usual."
	installStop = "The install stops or does not work until you correct this."
	installCan  = "The install can work. Look at it before you go on."
)

// ImpactUnknown is for a check that could not read its data.
const ImpactUnknown = "Not known: the check could not read its data."

// impacts has a line for each check. TestEachCheckHasImpact finds a check
// that is not here. One text for both: fail is empty.
var impacts = map[string]impact{
	"gh.cli-token":          {warn: "Your jobs do not use this token. The other GitHub checks need it."},
	"gh.host":               {fail: "This GitHub server is too old: jobs get no runner.", warn: "Your jobs run now. An old runner version can stop later."},
	"gh.auth":               {fail: "New jobs cannot start while JobVM cannot use GitHub.", warn: "Jobs can start, but some functions of JobVM do not work."},
	"gh.checks-permission":  {warn: "Your jobs run as usual. A job without a VM shows no reason on GitHub."},
	"gh.workflow-run-event": {warn: "Your jobs run as usual. The reports have less data."},
	"gh.runner-scope":       {fail: "Jobs of the owners below get no runner.", warn: "Jobs of the owners below can get no runner."},
	"gh.repo-access":        {fail: "Jobs of the repositories below wait and get no runner.", warn: "Not known: GitHub did not tell if these jobs can start."},
	"gh.webhook":            {fail: "JobVM gets no news of new jobs, so they wait.", warn: "JobVM can miss new jobs: they then start later."},
	"gh.deliveries":         {fail: "JobVM does not hear about new jobs: they wait.", warn: "JobVM can miss new jobs: they then start later."},
	"gh.latency":            {warn: "Your jobs run, but they start slowly."},
	"gh.stuck":              {warn: "The jobs below wait and have no runner."},
	"gh.run-test":           {fail: "The test job did not start: your jobs have the same problem."},

	"gitlab.api":        {fail: "GitLab jobs get no runner.", warn: "Some GitLab jobs can get no runner."},
	"gitlab.webhook":    {fail: "JobVM does not hear about new GitLab jobs: they wait.", warn: "JobVM can miss GitLab jobs: they then start later."},
	"gitlab.protected":  {warn: "GitLab jobs run as usual. This is a security risk."},
	"gitlab.tokens":     {fail: "GitLab jobs get no runner.", warn: "Some GitLab jobs can get no runner."},
	"gitlab.rotation":   {warn: "GitLab jobs run now. They stop when a token ends."},
	"gitlab.retry-user": {warn: "GitLab jobs run. A job on a VM that Google took back does not run again."},

	"pre.aws.credentials": {fail: installStop, warn: installCan},
	"pre.aws.region":      {fail: installStop, warn: installCan},
	"pre.aws.vcpu_quota":  {fail: installStop, warn: "Fewer jobs run at the same time than you planned."},
	"pre.aws.gpu_quota":   {fail: "GPU jobs cannot start.", warn: "Only GPU jobs have this problem."},
	"pre.aws.spot_slr":    {fail: "Spot VMs cannot start.", warn: "Spot VMs can fail to start."},
	"pre.aws.terraform":   {fail: installStop, warn: installCan},
	"aws.lambda":          {fail: noJobs, warn: startsLater},
	"aws.queues":          {fail: noJobs, warn: startsLater},
	"aws.scheduler":       {fail: "Old VMs stay and cost money. Lost jobs do not start again.", warn: "Old VMs can stay longer and cost money."},
	"aws.events":          {fail: "JobVM does not see when AWS stops a spot VM.", warn: "JobVM can see a stopped VM late."},
	"aws.state":           {fail: noJobs, warn: jobsGoOn + " The state data has less protection."},
	"aws.seal_key":        {fail: noJobs},
	"aws.images":          {fail: "Jobs that use a bad image cannot start.", warn: startsLater},
	"aws.runner_role":     {fail: "Your jobs run, but a job has more rights than it needs.", warn: "Your jobs run, but a job can have too many rights."},
	"aws.imds":            {fail: "Your jobs run, but a container can read the VM credentials.", warn: jobsGoOn + " This is a security risk."},
	"aws.quota":           {fail: "Jobs wait: the quota holds no VM.", warn: "In a large burst, some jobs wait."},
	"aws.vms":             {fail: "Old VMs cost money.", warn: "Your jobs run as usual. Old VMs cost money."},

	"gcp.apis":               {fail: noJobs, warn: "Some functions of JobVM do not work."},
	"gcp.run":                {fail: "The controller does not run: no job can start.", warn: startsLater},
	"gcp.run-status":         {fail: "The controller does not answer: no job can start.", warn: startsLater},
	"gcp.controller-startup": {fail: startsLater, warn: startsLater},
	"gcp.sa-controller":      {fail: "The controller has too few rights: jobs can fail to start.", warn: jobsGoOn + " Look at the rights of the controller."},
	"gcp.sa-runner":          {fail: "Jobs can fail, because the VMs have too few rights.", warn: jobsGoOn + " A job can have more rights than it needs."},
	"gcp.tasks":              {fail: "New jobs do not start.", warn: "Some jobs wait or did not start."},
	"gcp.tasks-completion":   {fail: "Your jobs run, but old VMs stay and cost money.", warn: "Your jobs run. Some old VMs can stay longer."},
	"gcp.secrets":            {fail: noJobs, warn: "Your jobs run now. A secret needs your attention."},
	"gcp.subnet":             {fail: "VMs cannot start or have no network.", warn: "Your jobs run. Traffic to Google can be slower or cost more."},
	"gcp.egress":             {fail: "Your jobs cannot reach the internet.", warn: "Your jobs can lose connections to the internet."},
	"gcp.firewall":           {fail: "Your jobs run, but others can reach the VMs from the internet.", warn: "Your jobs can lose connections to the internet."},
	"gcp.images":             {fail: "Jobs that use a bad image cannot start.", warn: "Your jobs run. An old image can make them slower."},
	"gcp.image-aliases":      {fail: "Jobs with the image names below cannot start.", warn: "Jobs with the image names below run, but look at the image."},
	"gcp.quota":              {fail: "Jobs wait: the quota does not hold one VM.", warn: "When many jobs start at the same time, some can wait."},
	"gcp.quota-view":         {warn: startsLater},
	"gcp.disk-fast-quota":    {fail: "Jobs with disk=fast do not start.", warn: "When many jobs use disk=fast, some can wait."},
	"gcp.quota-headroom":     {warn: "When many jobs start at the same time, some can wait."},
	"gcp.cache":              {fail: "Your jobs run, but the cache does not work: they are slower.", warn: "Your jobs run. The cache can be slower or cost more."},
	"gcp.state-lifecycle":    {fail: jobsGoOn + " Old state files stay.", warn: jobsGoOn + " Old state files stay."},
	"gcp.versions":           {fail: "The parts of JobVM do not match: jobs can fail.", warn: "Your jobs run. The parts of JobVM have different versions."},
	"gcp.bundle-hash":        {fail: "Your jobs run without the JobVM files that the VMs refuse.", warn: jobsGoOn + " The VMs do not check the JobVM files."},
	"gcp.registry-mirrors":   {fail: "Your jobs run. Container images can load more slowly.", warn: "Your jobs run. Container images can load more slowly."},
	"gcp.docker-cache":       {fail: "Your jobs run, but Docker builds do not use the cache.", warn: "Your jobs run. The Docker cache can cost more."},
	"gcp.vms":                {fail: "Old VMs cost money.", warn: "Your jobs run as usual. Old VMs cost money."},
	"gcp.sticky":             {fail: "Jobs with a sticky disk start without their data.", warn: "Jobs with a sticky disk can start without their data."},
	"gcp.installs":           {fail: "Two installs can start a VM for the same job. You then pay for both.", warn: "Two installs in one project can use the same quota."},
	"gcp.janitor":            {fail: "Old VMs stay and cost money. Lost jobs do not start again.", warn: "Old VMs can stay longer and cost money."},
	"gcp.errors":             {fail: "Some jobs can fail or wait. Look at the errors.", warn: "The controller had errors. Most jobs are not affected."},
	"gcp.billing-export":     {warn: jobsGoOn + " The real cost is not in the reports."},
	"gcp.cost-accuracy":      {warn: jobsGoOn + " The cost estimate can be wrong."},
	"gcp.insights-coverage":  {warn: jobsGoOn + " The reports have less data."},
	"gcp.console-database":   {warn: jobsGoOn + " The console pages can be slower."},
	"gcp.insights-tests":     {fail: jobsGoOn + " The test reports have no data.", warn: jobsGoOn + " Look at the setting of the test names."},
	"gcp.worker-pools":       {fail: "Jobs for these workers wait.", warn: "Jobs for these workers can wait."},
	"gcp.job-usage":          {fail: jobsGoOn + " You are above the job limit of the license.", warn: jobsGoOn + " You are near the job limit of the license."},
	"gcp.capacity-advice":    {warn: "Your jobs run. JobVM can choose a zone with fewer free VMs."},
	"gcp.pool-advisor":       {warn: "Your jobs run. A warm pool costs more or helps less than it should."},
	"gcp.license":            {fail: jobsGoOn + " JobVM does not refuse a job.", warn: jobsGoOn + " JobVM does not refuse a job."},
	"gcp.vendor-telemetry":   {warn: jobsGoOn},
	"gcp.provisioning":       {fail: "Some jobs got no VM.", warn: "Some jobs got no VM, or they wait."},
	"gcp.webhook-intake":     {fail: "JobVM does not hear about new jobs: they start late.", warn: "JobVM hears late about some jobs: they start later."},
	"gcp.event-origin":       {fail: jobsGoOn + " The reports can have wrong data.", warn: jobsGoOn + " The reports can have wrong data."},
	"gcp.github-budget":      {warn: "Your jobs run. JobVM makes fewer calls to GitHub, so some steps come later."},
	"gcp.boot-failures":      {fail: "Some VMs did not start. Their jobs waited for a new VM.", warn: "Some VMs did not start. Their jobs waited for a new VM."},
	"gcp.osv-scan":           {fail: jobsGoOn + " The package scan does not work.", warn: jobsGoOn + " The package scan can miss data."},
	"gcp.project-records":    {warn: jobsGoOn + " The reports have less data."},
	"gcp.features":           {warn: "Your jobs run. The settings below are a risk."},
	"gcp.optimizer-source":   {fail: jobsGoOn + " The page Optimize has no new data.", warn: jobsGoOn + " The page Optimize can have old data."},
	"gcp.egress-baseline":    {fail: jobsGoOn + " You get no alert about new network targets.", warn: jobsGoOn + " You can miss an alert about new network targets."},
	"gcp.ebpf-metrics":       {warn: jobsGoOn + " The network metrics can be wrong or cost more."},
	"gcp.attest-key":         {fail: "Jobs can fail to sign their results.", warn: jobsGoOn + " Look at the signature of the results."},
	"gcp.paid-logs":          {warn: jobsGoOn + " Google bills these logs."},
	"gcp.repo-sa":            {fail: "Jobs of the repositories below cannot start.", warn: "Jobs of the repositories below can fail."},
	"gcp.pool-repo-sa":       {warn: "Your jobs run. The warm pool costs money and serves no job."},
	"gcp.control":            {fail: "New jobs wait.", warn: "New jobs wait until you set the mode to active."},
	"gcp.spend":              {fail: "The spend limits can fail to stop new jobs.", warn: "The spend limits may not work as you expect."},
	"gcp.overflow-regions":   {fail: "Jobs cannot go to the regions below when the home region is full.", warn: "Fewer jobs can go to the regions below when the home region is full."},
	"gcp.cmek":               {fail: "VMs and data that need the key can fail.", warn: "Your jobs run now. Look at the key."},
	"gcp.profile-export":     {fail: jobsGoOn + " Your profiles do not arrive.", warn: jobsGoOn + " Some profiles can be missing."},
	"gcp.egress-proxy":       {fail: "Your jobs cannot reach the internet.", warn: "Your jobs run. There is no spare proxy."},
	"gcp.egress-nat":         {fail: "Your jobs cannot reach the internet.", warn: "Your jobs run. The internet access has no full spare."},
	"gcp.tasks-service":      {fail: "New jobs can fail to start.", warn: jobsGoOn + " Look at the rights of this service."},
	"gcp.console-iap":        {fail: jobsGoOn + " This console address does not work or is not protected.", warn: jobsGoOn + " Look at who can open the console."},
	"gcp.serverless-scaling": {fail: "Serverless jobs of the shapes below get no runner.", warn: "Fewer serverless jobs run at the same time, or idle runners cost money."},
	"gcp.scale-sets":         {fail: "Some jobs get no runner.", warn: "Some jobs can wait: their labels fit no scale set."},
	"gcp.gitlab-image":       {fail: "GitLab jobs get no runner.", warn: "Some GitLab jobs can get no runner."},
	"gcp.gitlab-identity":    {fail: "GitLab VMs cannot start.", warn: "GitLab jobs run. They have the rights of the GitHub jobs."},
	"gcp.terraform":          {warn: "Your jobs run now. The next terraform apply can change more than you expect."},

	"pre.gcp.project":          {fail: installStop, warn: installCan},
	"pre.gcp.billing":          {fail: installStop, warn: installCan},
	"pre.gcp.apis":             {fail: installStop, warn: installCan},
	"pre.gcp.iam":              {fail: installStop, warn: installCan},
	"pre.gcp.orgpolicy":        {fail: installStop, warn: installCan},
	"pre.gcp.quota":            {fail: "After the install, no job can start.", warn: "Fewer jobs run at the same time than you planned."},
	"pre.gcp.controller-image": {fail: installStop, warn: installCan},
	"pre.gcp.installs":         {fail: "Two installs can start a VM for the same job. You then pay for both.", warn: installCan},

	"pre.hl.env":          {fail: installStop, warn: installCan},
	"pre.hl.kvm":          {fail: "Virtual machines cannot start on this host.", warn: installCan},
	"pre.hl.incus":        {fail: installStop, warn: installCan},
	"pre.hl.image":        {fail: "No job can start without the image.", warn: installCan},
	"hl.controller":       {fail: "The controller does not answer: no job can start.", warn: startsLater},
	"hl.instances":        {fail: "Old instances use the memory of the host.", warn: "Your jobs run. Old instances use the memory of the host."},
	"hl.job-usage":        {fail: jobsGoOn + " You are above the job limit of the license.", warn: jobsGoOn + " You are near the job limit of the license."},
	"hl.license":          {fail: jobsGoOn + " JobVM does not refuse a job.", warn: jobsGoOn + " JobVM does not refuse a job."},
	"hl.vendor-telemetry": {warn: jobsGoOn},
}

func impactOf(id string, st provider.Status) string {
	i := impacts[id]
	if st == provider.Fail && i.fail != "" {
		return i.fail
	}
	return i.warn
}
