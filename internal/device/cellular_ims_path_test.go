package device

import (
	"fmt"
	"strings"
	"testing"
)

func TestClassifyCellularIMSErrorKeepsOuterNetFailure(t *testing.T) {
	err := fmt.Errorf("蜂窝数据已连接但无法访问外网，无法到达 ePDG")
	if got := classifyCellularIMSError(err); got != err {
		t.Fatalf("got %v", got)
	}
}

func TestClassifyCellularIMSErrorWrapsEPDGTimeout(t *testing.T) {
	err := classifyCellularIMSError(fmt.Errorf("runtimehost: SWu tunnel establishment failed: 等待 ePDG 隧道建立超时"))
	if err == nil || !strings.Contains(err.Error(), "无法到达运营商 ePDG") {
		t.Fatalf("err=%v", err)
	}
}
