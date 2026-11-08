package cron

import (
	"context"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeinventory"
	"github.com/go-co-op/gocron/v2"
	"github.com/uozi-tech/cosy/logger"
)

func setupNodeInventoryScanJob(scheduler gocron.Scheduler) (gocron.Job, error) {
	return scheduler.NewJob(
		gocron.DurationJob(15*time.Minute),
		gocron.NewTask(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			for _, summary := range nodeinventory.Scan(ctx) {
				if summary.Error != "" {
					logger.Warnf("Inventory scan failed for node %s: %s", summary.Name, summary.Error)
					continue
				}
				if summary.Unmanaged > 0 || summary.Drifted > 0 {
					logger.Warnf("Node %s inventory: %d unmanaged, %d drifted of %d files",
						summary.Name, summary.Unmanaged, summary.Drifted, summary.Total)
				}
			}
		}),
		gocron.WithName("node_inventory_scan"),
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
		gocron.WithStartAt(gocron.WithStartImmediately()),
	)
}
