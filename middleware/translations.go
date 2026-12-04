package middleware

import "github.com/hydroan/gst/internal/i18n"

// This file holds the sentences the middlewares of the package answer a
// client with, and registers their translations.

// bodyTooLargeMsg answers, with 400, a request whose body is over the limit.
const bodyTooLargeMsg = "request body too large"

// init registers the translations of the sentence above.
func init() {
	i18n.Register(i18n.Chinese, map[string]string{
		bodyTooLargeMsg: "请求体过大",
	})
	i18n.Register(i18n.TraditionalChinese, map[string]string{
		bodyTooLargeMsg: "請求主體過大",
	})
}
