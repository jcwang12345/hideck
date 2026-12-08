package device

import (
	"fmt"
	"strings"
)

func classifyCellularIMSError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "无法访问外网") {
		return err
	}
	if strings.Contains(msg, "ePDG") || strings.Contains(msg, "SWu tunnel") {
		return fmt.Errorf("蜂窝数据无法到达运营商 ePDG: %w", err)
	}
	return err
}
