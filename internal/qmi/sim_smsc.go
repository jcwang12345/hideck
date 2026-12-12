package qmicore

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/yibaiba/hideck/internal/apduarbiter"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

// ReadSIMSMSC reads EF_SMSP on the active SIM. The modem's WMS SMSC can
// retain an override after a profile switch, so it is not used here.
func (m *Manager) ReadSIMSMSC(ctx context.Context) (string, error) {
	if m == nil || m.qmiMgr == nil {
		return "", errors.New("QMI UIM is not available")
	}
	lease, err := m.acquireAPDUTransportLease(ctx, 6*time.Second, "sim_smsc_read", apduarbiter.APDUClassSMSC, 0, apduarbiter.TransportScopeExclusive)
	if err != nil {
		return "", err
	}
	if lease != nil {
		defer lease.Release()
		lease.Touch()
	}

	const fileID = 0x6F42
	const session = qmi.UIMSessionTypePrimaryGWProvisioning
	// Check DF_TELECOM and the active USIM application.
	paths := [][]byte{{0x00, 0x3f, 0x10, 0x7f}, {0x00, 0x3f, 0xff, 0x7f}}
	var readErr error
	for _, path := range paths {
		attrs, err := m.UIMGetFileAttributesWithSession(ctx, session, fileID, path)
		if err != nil {
			readErr = err
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			continue
		}
		if attrs == nil || attrs.RecordSize < 28 || attrs.RecordSize > 255 {
			continue
		}
		count := attrs.RecordCount
		if count == 0 {
			count = attrs.FileSize / attrs.RecordSize
		}
		for index := 1; index <= int(count); index++ {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			record, err := m.UIMReadRecordWithSession(ctx, session, fileID, path, uint16(index), attrs.RecordSize)
			if err != nil {
				readErr = err
				break
			}
			if record != nil && len(record.Data) == int(attrs.RecordSize) {
				if smsc := smsCenterFromRecord(record.Data); smsc != "" {
					return smsc, nil
				}
			}
		}
	}
	return "", readErr
}

// ETSI TS 131 102 §4.2.27 places the optional service center address in
// the fixed trailing 28 bytes of each record, after the alpha identifier.
func smsCenterFromRecord(record []byte) string {
	if len(record) < 28 {
		return ""
	}
	params := record[len(record)-28:]
	if params[0]&0x02 != 0 {
		return ""
	}
	address := params[13:25]
	length := int(address[0])
	if length < 2 || length >= len(address) || address[1]&0x80 == 0 {
		return ""
	}
	smsc, err := smscodec.DecodeAddressValue(address[1 : 1+length])
	digits := strings.TrimPrefix(smsc, "+")
	if err != nil || len(digits) == 0 || len(digits) > 15 {
		return ""
	}
	return smsc
}
