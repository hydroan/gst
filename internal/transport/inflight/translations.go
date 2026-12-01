package inflight

import "github.com/hydroan/gst/internal/i18n"

// OverloadedMsg is what the client of a request refused for the limit is
// told, the same sentence on both transports: the message of the 503 the
// HTTP listener answers with and of the Unavailable status the gRPC server
// answers with.
const OverloadedMsg = "the server is overloaded"

// init registers the translations of the sentence above.
func init() {
	i18n.Register(i18n.Chinese, map[string]string{
		OverloadedMsg: "服务器繁忙",
	})
	i18n.Register(i18n.TraditionalChinese, map[string]string{
		OverloadedMsg: "伺服器忙碌中",
	})
}
