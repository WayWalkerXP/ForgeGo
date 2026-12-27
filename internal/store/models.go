package store

import "time"

// Disposition represents the workflow state of a book in SQLite.
type Disposition string

const (
	DispositionIncoming      Disposition = "incoming"
	DispositionPendingReview Disposition = "pending_review"
	DispositionShelved       Disposition = "shelved"
	DispositionMissing       Disposition = "missing"
	DispositionQuarantined   Disposition = "quarantined"
	DispositionTrashed       Disposition = "trashed"
)

// Valid reports whether d is a recognized book disposition.
func (d Disposition) Valid() bool {
	switch d {
	case DispositionIncoming, DispositionPendingReview, DispositionShelved, DispositionMissing, DispositionQuarantined, DispositionTrashed:
		return true
	default:
		return false
	}
}

// Book represents a tracked audiobook keyed by its immutable FORGE_ID (UUIDv7).
type Book struct {
	ForgeID         string
	Fingerprint     string
	RelativePath    string
	Disposition     Disposition
	Author          string
	Title           string
	Subtitle        string
	Series          string
	SeriesIndex     string
	Narrator        string
	Year            *int
	Genre           string
	Publisher       string
	Language        string
	Comment         string
	DurationSec     float64
	BitrateKbps     int
	Channels        int
	Format          string
	AudibleASIN     string
	IncludeInRun    bool
	TagStamped      bool
	FileSize        int64
	FileMtime       int64
	MatchConfidence *float64
	RuntimeWarning  string
	CoverURL           string
	UseAudibleCover    bool
	DuplicateOf        string
	PreserveBitrate    bool
	ShelfSuffix        string
	DuplicateIgnoredOf string
	HasCover           *bool
	ChapterCount       *int
	TrackCount         *int
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// BookFilter narrows results returned by ListBooks.
type BookFilter struct {
	Disposition    Disposition
	Dispositions   []Disposition
	Search         string
	SearchField    string
	MissingASIN    bool
	DuplicatesOnly bool
	HealthIssue    string
	ForgeIDs       []string
	SortBy         string
	SortDir        string // "asc" or "desc"
	Limit          int
	Offset         int
}

// ArtifactType classifies a file artifact associated with a book.
type ArtifactType string

const (
	ArtifactSourceFile   ArtifactType = "source_file"
	ArtifactConvertedM4B ArtifactType = "converted_m4b"
	ArtifactCover        ArtifactType = "cover"
)

// Valid reports whether a is a recognized artifact type.
func (a ArtifactType) Valid() bool {
	switch a {
	case ArtifactSourceFile, ArtifactConvertedM4B, ArtifactCover:
		return true
	default:
		return false
	}
}

// BookArtifact links a physical file or derived artifact to a book.
type BookArtifact struct {
	ID            int64
	ForgeID       string
	ArtifactType  ArtifactType
	Path          string
	SizeBytes     int64
	SHA256Partial string
	CreatedAt     time.Time
}

// OperationType classifies a recorded pipeline or user mutation.
type OperationType string

const (
	OperationTagWrite        OperationType = "tag_write"
	OperationMove            OperationType = "move"
	OperationConvert         OperationType = "convert"
	OperationAIApply         OperationType = "ai_apply"
	OperationNormalize       OperationType = "normalize"
	OperationNormalizeFailed OperationType = "normalize_failed"
	OperationRevert          OperationType = "revert"
)

// Valid reports whether o is a recognized operation type.
func (o OperationType) Valid() bool {
	switch o {
	case OperationTagWrite, OperationMove, OperationConvert, OperationAIApply, OperationNormalize, OperationNormalizeFailed, OperationRevert:
		return true
	default:
		return false
	}
}

// OperationSource identifies what initiated an operation.
type OperationSource string

const (
	SourceAuto   OperationSource = "auto"
	SourceManual OperationSource = "manual"
	SourceAI     OperationSource = "ai"
)

// Valid reports whether s is a recognized operation source.
func (s OperationSource) Valid() bool {
	switch s {
	case SourceAuto, SourceManual, SourceAI:
		return true
	default:
		return false
	}
}

// Operation is an immutable audit record with before/after JSON snapshots for rollback.
type Operation struct {
	ID         int64
	ForgeID    string
	Operation  OperationType
	Source     OperationSource
	ModelName  string
	Confidence *float64
	BeforeJSON string
	AfterJSON  string
	RevertedAt *time.Time
	CreatedAt  time.Time
}

// ProposalStatus tracks the review lifecycle of an AI metadata proposal.
type ProposalStatus string

const (
	ProposalPending     ProposalStatus = "pending"
	ProposalAutoApplied ProposalStatus = "auto_applied"
	ProposalApproved    ProposalStatus = "approved"
	ProposalRejected    ProposalStatus = "rejected"
	ProposalReverted    ProposalStatus = "reverted"
)

// Valid reports whether s is a recognized proposal status.
func (s ProposalStatus) Valid() bool {
	switch s {
	case ProposalPending, ProposalAutoApplied, ProposalApproved, ProposalRejected, ProposalReverted:
		return true
	default:
		return false
	}
}

// AIProposal stores a structured metadata proposal produced by an AI adapter.
type AIProposal struct {
	ID             int64
	ForgeID        string
	Status         ProposalStatus
	Confidence     float64
	Provider       string
	Model          string
	PromptVersion  string
	ProposedJSON   string
	DiffSummary    string
	CreatedAt      time.Time
	ResolvedAt     *time.Time
	AcknowledgedAt *time.Time
}

// ProposalFilter narrows results returned by ListProposals.
type ProposalFilter struct {
	ForgeID            string
	Status             ProposalStatus
	UnacknowledgedOnly bool
	Limit              int
	Offset             int
}

// JobType identifies the kind of background job executed by the worker pool.
type JobType string

const (
	JobTypeScan                  JobType = "scan"
	JobTypeLibrarySync           JobType = "library_sync"
	JobTypeLibraryBatchNormalize JobType = "library_batch_normalize"
	JobTypeLibraryDuplicateScan  JobType = "library_duplicate_scan"
	JobTypeSeriesCatalogSync     JobType = "series_catalog_sync"
	JobTypeProbe                 JobType = "probe"
	JobTypeConvert               JobType = "convert"
	JobTypeAIClean               JobType = "ai_clean"
	JobTypeShelve                JobType = "shelve"
)

// Valid reports whether t is a recognized job type.
func (t JobType) Valid() bool {
	switch t {
	case JobTypeScan, JobTypeLibrarySync, JobTypeLibraryBatchNormalize, JobTypeLibraryDuplicateScan, JobTypeSeriesCatalogSync, JobTypeProbe, JobTypeConvert, JobTypeAIClean, JobTypeShelve:
		return true
	default:
		return false
	}
}

// JobStatus tracks execution state of a background job.
type JobStatus string

const (
	JobStatusQueued    JobStatus = "queued"
	JobStatusRunning   JobStatus = "running"
	JobStatusDone      JobStatus = "done"
	JobStatusFailed    JobStatus = "failed"
	JobStatusCancelled JobStatus = "cancelled"
)

// Valid reports whether s is a recognized job status.
func (s JobStatus) Valid() bool {
	switch s {
	case JobStatusQueued, JobStatusRunning, JobStatusDone, JobStatusFailed, JobStatusCancelled:
		return true
	default:
		return false
	}
}

// Job represents an asynchronous unit of work tracked in SQLite.
type Job struct {
	ID          int64
	ForgeID     *string
	Type        JobType
	Status      JobStatus
	ProgressPct float64
	Error       *string
	StartedAt   *time.Time
	FinishedAt  *time.Time
	CreatedAt   time.Time
}

// JobFilter narrows results returned by ListJobs.
type JobFilter struct {
	ForgeID string
	Type    JobType
	Status  JobStatus
	Limit   int
	Offset  int
}

// DuplicateConflict records two distinct paths sharing the same FORGE_ID.
type DuplicateConflict struct {
	ID         int64
	ForgeID    string
	PathA      string
	PathB      string
	DetectedAt time.Time
	ResolvedAt *time.Time
}

// IncomingTrackOverride stores a staged 1-based track position and chapter title
// for one audio file (rel_path relative to the book folder) of an incoming folder book.
type IncomingTrackOverride struct {
	BookID       string    `json:"book_id"`
	RelPath      string    `json:"rel_path"`
	TrackNumber  int       `json:"track_number"`
	ChapterTitle string    `json:"chapter_title"`
	UpdatedAt    time.Time `json:"updated_at"`
}
