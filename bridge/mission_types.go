package bridge

import "time"

// The types below decode legacy history only. No coordinator or step transitions
// consume them. New work uses MissionRecord and SubscriptionMessage.

// MissionInternalMaxBodyBytes is a mechanical parser/resource boundary, not a
// business contact or lifetime budget. Both the local CLI and HTTP control
// plane enforce it before allocating an unbounded request body.
const MissionInternalMaxBodyBytes int64 = 256 << 10

// MissionStatus is private Bridge state. It must not be copied into chat
// replies or model-authored visible text.
type MissionStatus string

const (
	MissionStatusActive     MissionStatus = "active"
	MissionStatusWaiting    MissionStatus = "waiting"
	MissionStatusAttention  MissionStatus = "attention"
	MissionStatusDelivering MissionStatus = "delivering"
	MissionStatusCompleted  MissionStatus = "completed"
	MissionStatusStopped    MissionStatus = "stopped"
)

// MissionOriginSurface records where the owner expects source-side updates and
// the final deliverable. Chat origins use the subscription's DingTalk route;
// console origins are durable private control-plane output and must never be
// converted into a source-chat send merely because the Mission is complete.
type MissionOriginSurface string

const (
	MissionOriginChat    MissionOriginSurface = "chat"
	MissionOriginConsole MissionOriginSurface = "console"
)

type MissionRequesterKind string

const (
	MissionRequesterPeer  MissionRequesterKind = "peer"
	MissionRequesterOwner MissionRequesterKind = "owner"
)

type MissionKnownResponsibility struct {
	PersonQuery      string `json:"person_query,omitempty"`
	Responsibility   string `json:"responsibility"`
	ExpectedEvidence string `json:"expected_evidence"`
}

// MissionBrief describes the final outcome rather than an intermediate send.
// It intentionally contains no numeric contact, redirect, send, or lifetime
// budgets: those are not part of the V1 authority model.
type MissionBrief struct {
	Goal                  string                       `json:"goal"`
	Deliverable           string                       `json:"deliverable"`
	CompletionCriteria    []string                     `json:"completion_criteria"`
	KnownResponsibilities []MissionKnownResponsibility `json:"known_responsibilities,omitempty"`
	RelevantContext       string                       `json:"relevant_context,omitempty"`
	Deadline              *time.Time                   `json:"deadline,omitempty"`
}

type MissionAttention struct {
	OccurrenceRef string `json:"occurrence_ref,omitempty"`
	Kind          string `json:"kind"`
	Message       string `json:"message"`
	RequiredInput string `json:"required_input,omitempty"`
	Blocking      bool   `json:"blocking"`
}

// Mission is the durable source authorization and business projection. The
// random Turn capability is deliberately absent; only its accepted source
// facts and normalized intent hash survive the creating Turn.
type Mission struct {
	ID                   string               `json:"id"`
	Ref                  string               `json:"ref"`
	Topic                string               `json:"topic"`
	OriginSubscriptionID string               `json:"origin_subscription_id"`
	OriginSurface        MissionOriginSurface `json:"origin_surface,omitempty"`
	// OriginEndpointRef binds the durable authorization to the exact DWS
	// organization/user-or-group route that accepted it. Subscription IDs can
	// be deleted and later reused, so the ID alone is not an authority boundary.
	OriginEndpointRef    string               `json:"origin_endpoint_ref,omitempty"`
	OriginItemID         string               `json:"origin_item_id"`
	OriginRevision       int64                `json:"origin_revision"`
	OriginMessageIDs     []string             `json:"origin_message_ids,omitempty"`
	RequesterRef         string               `json:"requester_ref,omitempty"`
	RequesterDisplayName string               `json:"requester_display_name"`
	RequesterKind        MissionRequesterKind `json:"requester_kind,omitempty"`
	Brief                MissionBrief         `json:"brief"`
	SourceEvidenceRefs   []string             `json:"source_evidence_refs,omitempty"`
	BeginIntentKey       string               `json:"begin_intent_key"`
	BeginPayloadHash     string               `json:"begin_payload_hash"`
	Status               MissionStatus        `json:"status"`
	Revision             int64                `json:"revision"`
	CoordinatorCursor    int64                `json:"coordinator_cursor,omitempty"`
	Attention            *MissionAttention    `json:"attention,omitempty"`
	// SuspendedAttention preserves a requester-facing business question while
	// an outbound delivery failure temporarily takes precedence. It is restored
	// only after every ambiguous/failed Mission-linked write is explicitly
	// resolved; it is never projected to chat-facing model context directly.
	SuspendedAttention *MissionAttention `json:"suspended_attention,omitempty"`
	// SourceAttentionDelivery* tracks the one attention child whose delivery
	// outcome cannot be represented by a MissionStep. Target/source-delivery
	// blockers live on their corresponding Step status instead.
	SourceAttentionDeliveryItemID string     `json:"source_attention_delivery_item_id,omitempty"`
	SourceAttentionDeliveryStatus string     `json:"source_attention_delivery_status,omitempty"`
	DeliveryStepID                string     `json:"delivery_step_id,omitempty"`
	CreatedAt                     time.Time  `json:"created_at"`
	UpdatedAt                     time.Time  `json:"updated_at"`
	CompletedAt                   *time.Time `json:"completed_at,omitempty"`
}

type MissionStepKind string

const (
	MissionStepExecutionEvidence MissionStepKind = "execution_evidence"
	MissionStepTargetQuestion    MissionStepKind = "target_question"
	MissionStepSourceDelivery    MissionStepKind = "source_delivery"
)

type MissionStepStatus string

const (
	MissionStepPlanned   MissionStepStatus = "planned"
	MissionStepQueued    MissionStepStatus = "queued"
	MissionStepWaiting   MissionStepStatus = "waiting"
	MissionStepObserved  MissionStepStatus = "observed"
	MissionStepCompleted MissionStepStatus = "completed"
	MissionStepFailed    MissionStepStatus = "failed"
	MissionStepUnknown   MissionStepStatus = "unknown"
	MissionStepBlocked   MissionStepStatus = "blocked"
)

// MissionStep records one recoverable unit of work. TargetQuestion steps use
// Criterion+DedupeKey to suppress repeat contact and AssignmentRef to bind an
// observation to the exact projected assignment.
type MissionStep struct {
	ID                      string          `json:"id"`
	MissionID               string          `json:"mission_id"`
	ParentStepID            string          `json:"parent_step_id,omitempty"`
	Kind                    MissionStepKind `json:"kind"`
	Criterion               string          `json:"criterion,omitempty"`
	DedupeKey               string          `json:"dedupe_key,omitempty"`
	AssignmentRef           string          `json:"assignment_ref,omitempty"`
	TargetSubscriptionID    string          `json:"target_subscription_id,omitempty"`
	TargetIdentityRef       string          `json:"target_identity_ref,omitempty"`
	TargetEndpointRef       string          `json:"target_endpoint_ref,omitempty"`
	TargetDisplayName       string          `json:"target_display_name,omitempty"`
	Purpose                 string          `json:"purpose"`
	ExpectedResponse        string          `json:"expected_response,omitempty"`
	ContextSummary          string          `json:"context_summary,omitempty"`
	ReferredByStepID        string          `json:"referred_by_step_id,omitempty"`
	ReferredByObservationID string          `json:"referred_by_observation_id,omitempty"`
	ChildItemID             string          `json:"child_item_id,omitempty"`
	ActionPlanID            string          `json:"action_plan_id,omitempty"`
	ActionID                string          `json:"action_id,omitempty"`
	// BlockingKind distinguishes a Proxy/runtime failure before an Action Plan
	// exists from a definite/unknown external delivery result. Step.Status alone
	// is intentionally too coarse to decide whether retrying could duplicate a
	// message.
	BlockingKind  string            `json:"blocking_kind,omitempty"`
	Status        MissionStepStatus `json:"status"`
	EvidenceRefs  []string          `json:"evidence_refs,omitempty"`
	ResultSummary string            `json:"result_summary,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	UpdatedAt     time.Time         `json:"updated_at"`
	CompletedAt   *time.Time        `json:"completed_at,omitempty"`
}

type MissionObservationKind string

const (
	MissionObservationFinding            MissionObservationKind = "finding"
	MissionObservationReferral           MissionObservationKind = "referral"
	MissionObservationNeedsClarification MissionObservationKind = "needs_clarification"
	MissionObservationCannotAnswer       MissionObservationKind = "cannot_answer"
	MissionObservationAmbiguous          MissionObservationKind = "ambiguous"
)

// MissionObservation contains stable inbox message IDs in EvidenceRefs. The
// Mission adapter validates that they belong to the current target Turn before
// this Store primitive is invoked.
type MissionObservation struct {
	ID                   string                 `json:"id"`
	MissionID            string                 `json:"mission_id"`
	IntentKey            string                 `json:"intent_key"`
	PayloadHash          string                 `json:"payload_hash"`
	AssignmentRef        string                 `json:"assignment_ref"`
	TargetSubscriptionID string                 `json:"target_subscription_id"`
	Kind                 MissionObservationKind `json:"kind"`
	Summary              string                 `json:"summary"`
	EvidenceRefs         []string               `json:"evidence_refs"`
	ReferralPersonQuery  string                 `json:"referral_person_query,omitempty"`
	CreatedAt            time.Time              `json:"created_at"`
}

type MissionWorkStatus string

const (
	MissionWorkParked  MissionWorkStatus = "parked"
	MissionWorkPending MissionWorkStatus = "pending"
	MissionWorkClaimed MissionWorkStatus = "claimed"
)

// MissionCoordinatorWork is the single mergeable durable coordinator work
// record stored inside each aggregate. A parked Mission owns no runtime.
type MissionCoordinatorWork struct {
	Status            MissionWorkStatus `json:"status"`
	RequestedRevision int64             `json:"requested_revision"`
	ClaimedRevision   int64             `json:"claimed_revision,omitempty"`
	Generation        string            `json:"generation,omitempty"`
	UpdatedAt         time.Time         `json:"updated_at"`
}

// MissionAggregate is persisted as one JSON row per Mission. Keeping steps,
// observations, and the one coordinator work in the same row gives Store
// mutations a single SQLite compare/commit boundary without adding a second
// scheduling database.
type MissionAggregate struct {
	RetiredAt    *time.Time             `json:"retired_at,omitempty"`
	Mission      Mission                `json:"mission"`
	Steps        []MissionStep          `json:"steps,omitempty"`
	Observations []MissionObservation   `json:"observations,omitempty"`
	Work         MissionCoordinatorWork `json:"work"`
}

type MissionLinkKind string

const (
	MissionLinkWork            MissionLinkKind = "work"
	MissionLinkTargetQuestion  MissionLinkKind = "target_question"
	MissionLinkSourceDelivery  MissionLinkKind = "source_delivery"
	MissionLinkSourceAttention MissionLinkKind = "source_attention"
)

// MissionLink is private Bridge metadata on a deterministic child InboxItem.
// It is persisted for recovery and attribution but is never rendered into the
// chat-facing Turn projection.
type MissionLink struct {
	MissionID     string          `json:"mission_id"`
	StepID        string          `json:"step_id,omitempty"`
	Kind          MissionLinkKind `json:"kind"`
	WorkKey       string          `json:"work_key,omitempty"`
	AssignmentRef string          `json:"assignment_ref,omitempty"`
	// EndpointRef is the exact outbound route authorized when this child was
	// created. It is rechecked both before Proxy activation and at the durable
	// pending->sending transition.
	EndpointRef string `json:"endpoint_ref,omitempty"`
}
