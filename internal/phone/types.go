package phone

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
)

var (
	ErrActiveCallHistoryDelete = errors.New("正在进行的通话记录不能删除")
	ErrAccessDenied            = errors.New("phone: access denied")
	ErrAccessScopeRequired     = errors.New("phone: authenticated user scope is required")
	ErrScopedStoreUnavailable  = errors.New("phone: scoped record store unavailable")
	ErrRecordingNotFound       = errors.New("phone: recording not found")
)

const (
	StatusCalling   = "calling"
	StatusRinging   = "ringing"
	StatusWaiting   = "waiting"
	StatusConnected = "connected"
	StatusCompleted = "completed"
	StatusMissed    = "missed"
	StatusRejected  = "rejected"
	StatusDeclined  = "declined"
	StatusBusy      = "busy"
	StatusFailed    = "failed"
)

// OutcomeNotPlaced represents a rejected dial request with no live call.
const OutcomeNotPlaced = "not_placed"

type VoiceGateway interface {
	SubscribeIncomingCalls(func(voicehost.IncomingCall)) func()
	SubscribeCallEvents(func(voicehost.CallEvent)) func()
	// A nonempty snapshot with an error retains an uncertain dial for control;
	// the error must still be exposed, not treated as successful dialing.
	BeginCall(context.Context, voicehost.BeginCallRequest) (voicehost.CallSnapshot, error)
	ActiveCall(deviceID string) *voicehost.CallSnapshot
	AnswerIncomingCall(context.Context, voicehost.AnswerRequest) (voicehost.AnswerResult, error)
	RejectIncomingCall(voicehost.RejectRequest) error
	HangupCall(context.Context, string, string) error
	SendCallDTMF(string, string, string) error
	HoldCall(context.Context, string, string) error
	ResumeCall(context.Context, string, string) error
	SwitchCall(string, string) error
	StartCallCapture(string, string, string) error
}

// callMediaAttacher is implemented by backends that can build an audio path for
// a call they already answered without the host having negotiated a media
// endpoint first. sdp is the host-facing plain SDP of the browser media; the
// returned offer is the backend's own endpoint to attach that media to.
type callMediaAttacher interface {
	AttachCallMedia(deviceID, callID, sdp string) (string, error)
}

type RecordStore interface {
	Upsert(context.Context, CallRecord) error
	List(context.Context, int) ([]CallRecord, error)
	Delete(context.Context, []uint64) ([]CallRecord, error)
	AbandonIncomplete(ctx context.Context, endedAt time.Time, reason string) error
}

// AccessScope is supplied by an authenticated transport. UserID is the stable
// application user ID, never a display name or request-supplied value.
type AccessScope struct {
	UserID        string
	Administrator bool
	AllowIncoming func(iccid, callee string) bool
}

type AudioTranscoder interface {
	ToMP3(context.Context, string) (string, error)
}

type AudioPromptDecoder interface {
	DecodePCM(context.Context, string) ([]int16, int, error)
}

type AutoAnswerConfig struct {
	AudioPath string
	Devices   map[string]AutoAnswerDeviceConfig
}

type AutoAnswerDeviceConfig struct {
	Enabled bool
	Delay   time.Duration
}

type AutoAnswerStatus struct {
	AudioPath string
	Devices   map[string]AutoAnswerDeviceConfig
}

type RealtimeCodec interface {
	SampleRate() int
	Decode(payload []byte) ([]int16, error)
	Encode(pcm []int16) ([]byte, error)
	Close() error
}

type RealtimeCodecFactory func(codec, fmtp string) (RealtimeCodec, error)

type ResultNotifier interface {
	NotifyIncomingCall(deviceID, caller, callee string)
	NotifyCallResult(deviceID, peer, direction, status, reason string, at time.Time)
}

type AutoAnswerRecordingNotification struct {
	DeviceID      string
	Peer          string
	RecordingPath string
	RecordingName string
	At            time.Time
}

type autoAnswerRecordingNotifier interface {
	NotifyAutoAnswerRecording(notification AutoAnswerRecordingNotification)
}

type ServiceOptions struct {
	QualityScope       func(context.Context, string) (string, bool)
	Gateway            VoiceGateway
	Store              RecordStore
	Transcoder         AudioTranscoder
	PromptDecoder      AudioPromptDecoder
	Notifier           ResultNotifier
	RecordingDir       string
	WebRTCUDPAddress   string
	WebRTCPublicHost   string
	WebRTCPublicPort   int
	ICEServers         []string
	RealtimeCodecs     []string
	NewRealtimeCodec   RealtimeCodecFactory
	RecoveryGrace      time.Duration
	ResolveICCID       func(string) string
	ResolvePhoneRegion func(context.Context, string) string
	SharedIncoming     func(context.Context, string, string) bool
	PreferG711Inbound  func(string) bool
	AutoAnswer         AutoAnswerConfig
	OnTerminal         func(CallRecord)
}

type CallRecord struct {
	ID              uint64     `json:"id"`
	CallID          string     `json:"call_id"`
	DeviceID        string     `json:"device_id"`
	ICCID           string     `json:"iccid,omitempty"`
	UserID          string     `json:"user_id,omitempty"`
	PoolID          string     `json:"pool_id,omitempty"`
	CardID          string     `json:"card_id,omitempty"`
	ProfileID       string     `json:"profile_id,omitempty"`
	NumberID        string     `json:"number_id,omitempty"`
	SourceNumber    string     `json:"source_number,omitempty"`
	RequestID       string     `json:"request_id,omitempty"`
	CallTaskItemID  string     `json:"call_task_item_id,omitempty"`
	ResourceLeaseID string     `json:"resource_lease_id,omitempty"`
	Direction       string     `json:"direction"`
	Peer            string     `json:"peer"`
	Status          string     `json:"status"`
	StartedAt       time.Time  `json:"started_at"`
	AnsweredAt      *time.Time `json:"answered_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
	DurationSeconds int64      `json:"duration_seconds"`
	EndReason       string     `json:"end_reason,omitempty"`
	OutcomeKind     string     `json:"outcome_kind,omitempty"`
	SIPCode         int        `json:"sip_code,omitempty"`
	SIPReason       string     `json:"sip_reason,omitempty"`
	Terminator      string     `json:"terminator,omitempty"`
	Codec           string     `json:"codec,omitempty"`
	QualityScope    string     `json:"-"`
	QualityMode     string     `json:"-"`
	RecordingName   string     `json:"recording_name,omitempty"`
	PCAPName        string     `json:"pcap_name,omitempty"`
	RecordingError  string     `json:"recording_error,omitempty"`
}

type CallView struct {
	CallID         string     `json:"call_id"`
	DeviceID       string     `json:"device_id"`
	UserID         string     `json:"user_id,omitempty"`
	PoolID         string     `json:"pool_id,omitempty"`
	SourceNumber   string     `json:"source_number,omitempty"`
	RequestID      string     `json:"request_id,omitempty"`
	Direction      string     `json:"direction"`
	Peer           string     `json:"peer"`
	Status         string     `json:"status"`
	MediaID        string     `json:"media_id,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	AnsweredAt     *time.Time `json:"answered_at,omitempty"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
	EndReason      string     `json:"end_reason,omitempty"`
	OutcomeKind    string     `json:"outcome_kind,omitempty"`
	SIPCode        int        `json:"sip_code,omitempty"`
	SIPReason      string     `json:"sip_reason,omitempty"`
	Terminator     string     `json:"terminator,omitempty"`
	Codec          string     `json:"codec,omitempty"`
	RecordingError string     `json:"recording_error,omitempty"`
	ReadOnly       bool       `json:"read_only"`
	Held           bool       `json:"held"`
	SharedGuest    bool       `json:"shared_guest,omitempty"`
	SharedJoined   bool       `json:"shared_joined,omitempty"`
	SharedIncoming bool       `json:"shared_incoming,omitempty"`
}

type StartCallRequest struct {
	Owner            string
	DeviceID         string
	Callee           string
	MediaID          string
	Lease            string
	PoolID           string
	CardID           string
	ProfileID        string
	NumberID         string
	SourceNumber     string
	RequestID        string
	CallTaskItemID   string
	CallTaskSequence bool
	ResourceLeaseID  string
	ExpectedICCID    string `json:"-"`
	DialDestination  string // E.164 target checked by the source-number policy.
}

type ControlRequest struct {
	Owner   string
	CallID  string
	MediaID string
	Lease   string
}

type RefreshRequest struct {
	Owner    string
	CallID   string
	MediaID  string
	Lease    string
	Takeover bool
}

type Event struct {
	ID                  uint64    `json:"id"`
	Type                string    `json:"type"`
	Call                CallView  `json:"call"`
	Time                time.Time `json:"time"`
	incoming            incomingTarget
	guest               *CallView
	joinable            bool
	awaitingSharedOwner bool
	recipient           string
}

type incomingTarget struct {
	iccid  string
	callee string
}

type activeCall struct {
	prompt            *outboundPrompt
	mediaRefresh      sync.Mutex
	view              CallView
	record            CallRecord
	owner             string
	lease             string
	mediaID           string
	incomingSDP       string
	incomingTarget    incomingTarget
	sharedIncoming    bool
	sharedGuest       *MediaSession
	recordingBase     string
	userRejected      bool
	terminal          bool
	disconnectPending *pendingMediaDrop
	mixedRecorder     *mixedRecorder
	mixedAudioPath    string
	mixedRecordOnce   sync.Once
	mixedAttempted    bool
	autoAnswered      bool
	autoAnswerTimer   *time.Timer
	taskRingTimer     *time.Timer
	taskRingExpired   bool
	controlPending    bool
	terminalDone      chan struct{}
	terminalOnce      sync.Once
	finalizedDone     chan struct{}
	finalizedOnce     sync.Once
}

// unbound reports whether no browser has taken this call yet. A call the modem
// answered on its own (a waiting call accepted while the previous one was hung
// up) and a ringing inbound call both look like this: there is no owner to
// protect, so a lease comparison would only lock the caller out.
func (call *activeCall) unbound() bool {
	return call != nil && call.owner == "" && call.lease == ""
}

func (call *activeCall) snapshot(lease string) CallView {
	view := call.view
	view.ReadOnly = call.lease != "" && call.lease != lease
	if call.lease == "" && view.Status == StatusConnected {
		view.ReadOnly = true
	}
	return view
}
