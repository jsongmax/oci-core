package instancesvc

import (
	"errors"
	"strings"
	"testing"

	"ocicore/internal/i18n"
	"ocicore/internal/ociclient"
)

func TestHasAttachedBoot(t *testing.T) {
	cases := []struct {
		name string
		atts []ociclient.BootVolumeAttachment
		want bool
	}{
		{"空", nil, false},
		{"只有已分离的", []ociclient.BootVolumeAttachment{{LifecycleState: "DETACHED"}}, false},
		{"挂着", []ociclient.BootVolumeAttachment{{LifecycleState: "DETACHED"}, {LifecycleState: "ATTACHED"}}, true},
		{"正在挂", []ociclient.BootVolumeAttachment{{LifecycleState: "ATTACHING"}}, true},
	}
	for _, c := range cases {
		if got := hasAttachedBoot(c.atts); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestExplainReplaceError(t *testing.T) {
	quota := &ociclient.APIError{StatusCode: 400, Code: "QuotaExceeded",
		Message: "bootVolumeQuota Service limit reached.", Class: ociclient.ClassQuotaExceeded}
	noBoot := &ociclient.APIError{StatusCode: 400, Code: "InvalidParameter",
		Message: "Instance ocid1.instance.x does not have a boot volume attachment.", Class: ociclient.ClassBadRequest}
	other := &ociclient.APIError{StatusCode: 400, Code: "InvalidParameter", Message: "bad image", Class: ociclient.ClassBadRequest}

	for _, c := range []struct {
		name    string
		in      error
		wrapped bool
		gb      string
	}{
		{"配额", quota, true, "50"},
		{"没有引导卷", noBoot, true, ""},
		{"其它", other, false, ""},
		{"非 OCI 错误", errors.New("boom"), false, ""},
	} {
		got := explainReplaceError(c.in, 50)
		if (got != c.in) != c.wrapped {
			t.Errorf("%s: wrapped = %v, want %v (%v)", c.name, got != c.in, c.wrapped, got)
		}
		// 包了说明之后原始错误必须还在链上：任务页要靠它显示错误码。
		_, inOK := ociclient.AsAPIError(c.in)
		if _, gotOK := ociclient.AsAPIError(got); gotOK != inOK {
			t.Errorf("%s: APIError lost from chain", c.name)
		}
		if text := i18n.Message(i18n.ZH, got); c.gb != "" && !strings.Contains(text, c.gb+" GB") {
			t.Errorf("%s: %q should mention %s GB", c.name, text, c.gb)
		}
	}
}
