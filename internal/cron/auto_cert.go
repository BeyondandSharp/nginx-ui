package cron

import (
	"time"

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/site"
	"github.com/go-co-op/gocron/v2"
	"github.com/uozi-tech/cosy/logger"
)

// setupAutoCertJob initializes the automatic certificate renewal job.
//
// The controller keeps the due decision (ARI for short-lived certificates,
// otherwise the remaining-validity threshold) and dispatches the execution to
// the cert-store-node module on the node that owns each certificate; the job
// never runs an ACME client in the controller. A certificate whose module or
// seeded record is missing fails with a clear error instead of falling back to
// the controller ACME paths.
//
// After that controller-row loop, cert.AutoCert also runs the node-only renewal
// pass: it lists the auto-cert records of the local full core and of every
// enabled runtime node, skips the records a controller row already covers, and
// renews the due ones through the node-side threshold plan. Self-signed renewal
// has its own job.
func setupAutoCertJob(scheduler gocron.Scheduler) (gocron.Job, error) {
	job, err := scheduler.NewJob(gocron.DurationJob(30*time.Minute),
		gocron.NewTask(cert.AutoCert),
		gocron.WithSingletonMode(gocron.LimitModeWait),
		gocron.JobOption(gocron.WithStartImmediately()))
	if err != nil {
		logger.Errorf("AutoCert Job: Err: %v", err)
		return nil, err
	}
	return job, nil
}

// setupCertExpiredJob initializes the certificate expiration check job
func setupCertExpiredJob(scheduler gocron.Scheduler) (gocron.Job, error) {
	job, err := scheduler.NewJob(gocron.DurationJob(6*time.Hour),
		gocron.NewTask(runCertificateHealthChecks),
		gocron.WithSingletonMode(gocron.LimitModeWait),
		gocron.JobOption(gocron.WithStartImmediately()))
	if err != nil {
		logger.Errorf("CertExpired Job: Err: %v", err)
		return nil, err
	}
	return job, nil
}

func runCertificateHealthChecks() {
	cert.ExpiredNotify()
	if _, err := site.MigrateLegacyCertificatePaths(); err != nil {
		logger.Errorf("Certificate path migration: %v", err)
	}
}

// setupSelfSignedCertRenewalJob initializes the self-signed certificate renewal job
func setupSelfSignedCertRenewalJob(scheduler gocron.Scheduler) (gocron.Job, error) {
	job, err := scheduler.NewJob(gocron.DurationJob(30*time.Minute),
		gocron.NewTask(cert.RenewSelfSignedCerts),
		gocron.WithSingletonMode(gocron.LimitModeWait),
		gocron.JobOption(gocron.WithStartImmediately()))
	if err != nil {
		logger.Errorf("SelfSignedCertRenewal Job: Err: %v", err)
		return nil, err
	}
	return job, nil
}
