package store

import "gorm.io/gorm"

// addDeploymentServiceLevel adds the service level and the held-sleep flag
// (191 moved the flag to the instances).
// An existing deployment reads as resident, and one asleep now (ordered
// deployment-wide, or with a replica at a sleep level) is held: before the
// flag nothing woke a sleeper on request, so none is woken by one after it.
func addDeploymentServiceLevel(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Deployment{}) {
		return nil
	}
	added := false
	if !db.Migrator().HasColumn(&deploymentServiceColumns{}, "ServiceLevel") {
		if err := db.Migrator().AddColumn(&deploymentServiceColumns{}, "ServiceLevel"); err != nil {
			return err
		}
	}
	if !db.Migrator().HasColumn(&deploymentSleepHeldColumn{}, "SleepHeld") {
		if err := db.Migrator().AddColumn(&deploymentSleepHeldColumn{}, "SleepHeld"); err != nil {
			return err
		}
		added = true
	}
	if !added {
		return nil
	}
	held := `UPDATE deployments SET sleep_held = 1 WHERE desired_sleep > 0`
	if db.Migrator().HasTable(&Instance{}) && db.Migrator().HasColumn(&Instance{}, "SleepLevel") {
		held += ` OR id IN (SELECT deployment_id FROM instances WHERE sleep_level > 0)`
	}
	if !db.Migrator().HasColumn(&Deployment{}, "DesiredSleep") {
		return nil
	}
	return db.Exec(held).Error
}

// addDeploymentYieldPolicy replaces the service level and the idle sleep
// with the yield policy and its parameters (docs/explanation/
// service-levels.md). Each service level becomes the policy and parameters
// it stood for. A deployment with idle sleep on keeps it as auto sleep, at
// the idle time and level it had (at least 30 seconds), which makes it a
// custom policy: the idle time then also serves its yields. The old columns
// go, so the policy has one source.
func addDeploymentYieldPolicy(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Deployment{}) {
		return nil
	}
	for _, column := range []string{"YieldPolicy", "AutoSleep", "IdleSec", "SleepLevelPref", "MinServeSec", "Unfinished", "UnfinishedWaitSec", "HoldMaxSec"} {
		if db.Migrator().HasColumn(&deploymentYieldColumns{}, column) {
			continue
		}
		if err := db.Migrator().AddColumn(&deploymentYieldColumns{}, column); err != nil {
			return err
		}
	}
	if db.Migrator().HasColumn(&deploymentServiceColumns{}, "service_level") {
		for _, p := range presetColumns {
			err := db.Exec(`UPDATE deployments SET yield_policy = ?, idle_sec = ?, sleep_level_pref = ?, min_serve_sec = ?,
				unfinished = ?, unfinished_wait_sec = ?, hold_max_sec = ? WHERE service_level = ?`,
				p.yield, p.idleSec, p.sleepLevel, p.minServeSec, p.unfinished, p.waitSec, p.holdSec, p.level).Error
			if err != nil {
				return err
			}
		}
		// A level the table does not know reads as resident, as it always did.
		if err := db.Exec(`UPDATE deployments SET yield_policy = 'never', idle_sec = 0, sleep_level_pref = '', min_serve_sec = 0,
			unfinished = '', unfinished_wait_sec = 0, hold_max_sec = 0
			WHERE service_level NOT IN ('resident', 'online', 'shared', 'offline')`).Error; err != nil {
			return err
		}
	}
	if db.Migrator().HasColumn(&deploymentServiceColumns{}, "idle_sleep_after_sec") {
		levelOf := `'l2'`
		if db.Migrator().HasColumn(&deploymentServiceColumns{}, "idle_sleep_level") {
			levelOf = `CASE idle_sleep_level WHEN 1 THEN 'l1' ELSE 'l2' END`
		}
		err := db.Exec(`UPDATE deployments SET auto_sleep = 1, idle_sec = MAX(idle_sleep_after_sec, 30),
			sleep_level_pref = ` + levelOf + `,
			hold_max_sec = CASE WHEN hold_max_sec = 0 THEN 120 ELSE hold_max_sec END
			WHERE idle_sleep_after_sec > 0`).Error
		if err != nil {
			return err
		}
	}
	for _, column := range []string{"service_level", "idle_sleep_after_sec", "idle_sleep_level"} {
		if db.Migrator().HasColumn(&deploymentServiceColumns{}, column) {
			if err := dropColumn(db, "deployments", column); err != nil {
				return err
			}
		}
	}
	return nil
}

// reshapeDeploymentYieldPolicy gives the yield policy the parameters every
// policy but never now shares (docs/explanation/service-levels.md):
//   - Auto sleep goes: a deployment sleeps for a waiter only. One that had
//     it keeps its policy, and a never one with it stays never.
//   - A timeslice deployment's least turn becomes its turn (max_serve_sec),
//     at least 30 seconds, and its idle time is kept within it.
//   - An anytime deployment gets the idle time it had built in, 30 seconds.
//   - Waiting without bound for unfinished requests becomes waiting the
//     longest that may be stated, 600 seconds.
//   - Idle times under 15 seconds cannot be, and holds over an hour neither.
func reshapeDeploymentYieldPolicy(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Deployment{}) {
		return nil
	}
	if !db.Migrator().HasColumn(&Deployment{}, "MaxServeSec") {
		if err := db.Migrator().AddColumn(&Deployment{}, "MaxServeSec"); err != nil {
			return err
		}
	}
	steps := []string{
		`UPDATE deployments SET idle_sec = 0, sleep_level_pref = '', hold_max_sec = 0 WHERE yield_policy = 'never'`,
		`UPDATE deployments SET idle_sec = 30 WHERE yield_policy = 'anytime' AND idle_sec = 0`,
		`UPDATE deployments SET unfinished = 'wait', unfinished_wait_sec = 600 WHERE unfinished = 'wait_unbounded'`,
	}
	if db.Migrator().HasColumn(&deploymentYieldColumns{}, "min_serve_sec") {
		steps = append(steps, `UPDATE deployments SET max_serve_sec = MIN(MAX(min_serve_sec, 30), 86400) WHERE yield_policy = 'timeslice'`)
	}
	steps = append(steps,
		`UPDATE deployments SET max_serve_sec = 120 WHERE yield_policy = 'timeslice' AND max_serve_sec = 0`,
		`UPDATE deployments SET idle_sec = MAX(idle_sec, 15) WHERE yield_policy IN ('idle', 'timeslice', 'anytime')`,
		`UPDATE deployments SET idle_sec = max_serve_sec WHERE yield_policy = 'timeslice' AND idle_sec > max_serve_sec`,
		`UPDATE deployments SET hold_max_sec = 3600 WHERE hold_max_sec > 3600`,
	)
	for _, step := range steps {
		if err := db.Exec(step).Error; err != nil {
			return err
		}
	}
	return dropColumns(db, "deployments", "auto_sleep", "min_serve_sec")
}
