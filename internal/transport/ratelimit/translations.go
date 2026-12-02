package ratelimit

import "github.com/hydroan/gst/internal/i18n"

// The sentences a limiter answers a client with, the same on both
// transports: a key over its rate, the message of the 429 the HTTP listener
// answers with and of the ResourceExhausted status the gRPC server answers
// with; and a bucket that could not be read, 500 and Internal.
const (
	TooManyRequestsMsg = "too many requests"
	UnavailableMsg     = "rate limiter unavailable"
)

// init registers the translations of the sentences above.
func init() {
	i18n.Register(i18n.Chinese, map[string]string{
		TooManyRequestsMsg: "请求过于频繁，请稍后再试",
		UnavailableMsg:     "限流服务暂时不可用",
	})
	i18n.Register(i18n.TraditionalChinese, map[string]string{
		TooManyRequestsMsg: "請求過於頻繁，請稍後再試",
		UnavailableMsg:     "流量限制服務暫時無法使用",
	})
}
