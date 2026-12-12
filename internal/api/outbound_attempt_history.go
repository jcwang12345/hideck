package api

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
)

const outboundAttemptKey = "outbound_attempt_history"

var historyCalleePattern = regexp.MustCompile(`^\+?[0-9]{1,32}$`)

type outboundAttempt struct {
	userID      string
	request     *dispatchCallRequest
	startedAt   time.Time
	failureCode string
	callCreated bool
}

func trackOutboundAttempt(c *gin.Context, userID string, request *dispatchCallRequest) *outboundAttempt {
	attempt := &outboundAttempt{userID: userID, request: request, startedAt: time.Now(), failureCode: "dial_failed"}
	c.Set(outboundAttemptKey, attempt)
	return attempt
}

func noteOutboundAttemptFailure(c businessContext, code string) {
	if value, ok := c.Get(outboundAttemptKey); ok {
		if attempt, ok := value.(*outboundAttempt); ok {
			attempt.failureCode = code
		}
	}
}

func (attempt *outboundAttempt) recordFailure(c *gin.Context) {
	if attempt.callCreated || c.Writer.Status() < http.StatusBadRequest ||
		db.DB == nil || !historyCalleePattern.MatchString(attempt.request.Callee) {
		return
	}
	endedAt := time.Now()
	record := phone.CallRecord{
		CallID: "attempt-" + uuid.NewString(), UserID: attempt.userID,
		Direction: "outbound", Peer: attempt.request.Callee, Status: phone.StatusFailed,
		StartedAt: attempt.startedAt, EndedAt: &endedAt,
		EndReason: attempt.failureCode, OutcomeKind: phone.OutcomeNotPlaced,
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
	defer cancel()
	if err := db.NewVoiceCallStore(db.DB).Upsert(ctx, record); err != nil {
		logger.Warn("记录外呼尝试失败", "request_id", requestID(c), "err", err)
	}
}
