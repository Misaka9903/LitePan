package pan115open

import (
	"context"
	"io"
	"net/url"
	"testing"

	"litepan/internal/domain"
)

func TestRetryableNetError(t *testing.T) {
	timeout := &url.Error{Op: "Post", URL: "https://proapi.115.com/open/ufile/delete", Err: context.DeadlineExceeded}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"无错误", nil, false},
		{"超时", context.DeadlineExceeded, true},
		{"超时（被 domain 包装）", domain.Wrap(domain.CodeDriverError, timeout), true},
		{"URL 错误", &url.Error{Op: "Post", Err: io.EOF}, true},
		{"读到一半断开", io.ErrUnexpectedEOF, true},
		{"业务错误不重试", domain.Errorf(domain.CodeDriverError, "115 HTTP 500"), false},
		{"普通错误不重试", domain.Errorf(domain.CodeValidation, "file_id 不能为空"), false},
	}
	for _, c := range cases {
		if got := retryableNetError(c.err); got != c.want {
			t.Errorf("%s: retryableNetError = %v, want %v", c.name, got, c.want)
		}
	}
}
