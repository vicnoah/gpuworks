package store

import "time"

// The shapes of deployments, instances and deleted_deployments that the
// migrations before 265 create and extend. Those migrations once used the
// live entities, which now carry tenant_id (and, on deployments,
// owner_account_id) with no default (ADR 0094 decision 6, ADR 0099
// decision 3); SQLite refuses to add such a column to a table that has
// rows, so a database upgraded from before 265 could not get past them.
// Each shape is the entity as it was just before migration 265, frozen:
// a historical migration that ran AutoMigrate on the entity runs it on the
// shape instead, so it creates the table or adds the columns it always
// did, and a new database and an upgraded one reach migration 265 in the
// same shape and leave it with the same schema. They never change again.
// The shapes give their columns no SQL type of their own: GORM writes every
// string as SQLite's text, which is what the entities' type:text says.

// deploymentBeforeTenants is deployments before migration 265.
type deploymentBeforeTenants struct {
	ID                       uint   `gorm:"primaryKey"`
	Name                     string `gorm:"size:128;index"`
	ModelID                  uint   `gorm:"index"`
	TemplateID               uint   `gorm:"index"`
	TemplateSpecSource       string `gorm:"size:16;index"`
	TemplateSpecName         string `gorm:"size:160;index"`
	TemplateScenario         string `gorm:"size:32"`
	TemplateDeviated         bool
	CatalogSelectionSnapshot string `gorm:"column:template_snapshot"`
	NodeID                   uint   `gorm:"index"`
	NodeIDs                  string
	ServedName               string `gorm:"size:128;index"`
	SaveToStorageID          uint   `gorm:"column:weight_storage_id;index"`
	Engine                   string `gorm:"size:32;index"`
	Image                    string `gorm:"size:255;index"`
	QuickParams              string
	ExtraArgs                string
	Env                      string
	ContainerOverrides       string
	Replicas                 int
	RoutingPolicy            string `gorm:"column:routing_policy;size:32"`
	CPULimitMillis           int64  `gorm:"column:cpu_limit_millis;not null;default:0"`
	MemoryLimitBytes         int64  `gorm:"column:memory_limit_bytes;not null;default:0"`
	VRAMLimitBytes           int64
	PartitionBackend         string `gorm:"size:48"`
	SMLimitPct               int
	Sleepable                bool
	DesiredSleep             int
	Placement                string
	DistGroup                string `gorm:"size:64;index"`
	DistRole                 string `gorm:"size:16"`
	NNodes                   int
	NodeRank                 int
	MasterAddr               string `gorm:"size:128"`
	MasterPort               int
	PlacementStrategy        PlacementStrategy `gorm:"size:16;not null;default:spread"`
	UnitsAuto                bool              `gorm:"not null;default:false"`
	StartTimeoutSec          int               `gorm:"not null;default:0"`
	HealthCheck              bool              `gorm:"not null;default:false"`
	HealthCheckThresholdSec  int               `gorm:"not null;default:60"`
	TokenizeDisabled         bool              `gorm:"not null;default:false"`
	PriorityScheduling       bool              `gorm:"not null;default:false"`
	NodeReplaceAfterSec      int               `gorm:"not null;default:600"`
	YieldPolicy              string            `gorm:"size:16;not null;default:'never'"`
	IdleSec                  int               `gorm:"not null;default:0"`
	SleepLevelPref           string            `gorm:"size:8;not null;default:''"`
	MaxServeSec              int               `gorm:"not null;default:0"`
	Unfinished               string            `gorm:"size:16;not null;default:''"`
	UnfinishedWaitSec        int               `gorm:"not null;default:0"`
	HoldMaxSec               int               `gorm:"not null;default:0"`
	State                    DeploymentState   `gorm:"column:desired_state;size:16;index"`
	RestartRequestedAt       *time.Time
	CreatedAt                time.Time
	UpdatedAt                time.Time
}

func (deploymentBeforeTenants) TableName() string { return "deployments" }

// instanceBeforeTenants is instances before migration 265.
type instanceBeforeTenants struct {
	ID                           uint   `gorm:"primaryKey"`
	UUID                         string `gorm:"uniqueIndex;size:64"`
	DeploymentID                 uint   `gorm:"index"`
	NodeID                       uint   `gorm:"index"`
	State                        string `gorm:"size:16;index"`
	GPUIndexes                   string `gorm:"size:64"`
	GPUIdents                    string `gorm:"size:512;column:gpu_idents"`
	Ports                        string `gorm:"size:128"`
	APIPort                      int
	ContainerID                  string `gorm:"size:128"`
	Image                        string `gorm:"size:255;index"`
	ImageDigestID                string `gorm:"size:128"`
	DesiredStateJSON             string `gorm:"column:spec"`
	RuntimeObservation           string
	RuntimeObservationReceivedAt *time.Time
	Measured                     string
	ScheduleExpl                 string
	DirectAddr                   string `gorm:"size:128"`
	TranscriptionServed          *bool
	Message                      string `gorm:"size:512"`
	RuntimeFailure               string
	FailedAt                     *time.Time
	Phase                        string `gorm:"size:32"`
	Progress                     float64
	BytesDone                    int64
	BytesTotal                   int64
	RateBPS                      int64
	SleepLevel                   int
	SleepResidueBytes            int64
	L1HostBufferHeld             bool       `gorm:"not null;default:false"`
	WakeWaitingSince             *time.Time `gorm:"index"`
	SleepHeld                    bool       `gorm:"not null;default:false"`
	DistGroup                    string     `gorm:"size:64;index"`
	DistRole                     string     `gorm:"size:16"`
	NNodes                       int
	NodeRank                     int
	Headless                     bool
	DistAttempt                  int
	Role                         string `gorm:"size:32;index"`
	CreatedAt                    time.Time
	UpdatedAt                    time.Time
}

func (instanceBeforeTenants) TableName() string { return "instances" }

// deletedDeploymentBeforeTenants is deleted_deployments before migration
// 265.
type deletedDeploymentBeforeTenants struct {
	ID         uint   `gorm:"primaryKey;autoIncrement:false"`
	Name       string `gorm:"size:128"`
	ServedName string `gorm:"size:128"`
	DeletedAt  time.Time
}

func (deletedDeploymentBeforeTenants) TableName() string { return "deleted_deployments" }
