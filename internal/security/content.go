package security

import (
	"mime"
	"strings"
)

// UserContentCSP 隔离所有用户上传/托管的原始文件内容，禁止脚本执行、表单提交与基址劫持。
const UserContentCSP = "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'"

// IsActiveContentType 判断 MIME 类型是否属于可在浏览器上下文执行脚本或承载活动文档的类型。
func IsActiveContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.ToLower(strings.Split(contentType, ";")[0]))
	} else {
		mediaType = strings.ToLower(mediaType)
	}

	if strings.HasSuffix(mediaType, "+xml") {
		return true
	}
	switch mediaType {
	case "text/html",
		"application/xhtml+xml",
		"image/svg+xml",
		"text/xml",
		"application/xml",
		"text/javascript",
		"application/javascript",
		"application/x-javascript",
		"application/ecmascript",
		"text/ecmascript",
		"text/xsl":
		return true
	default:
		return false
	}
}

// SanitizeHeaderFilename 清理响应头文件名中的控制字符与引号，防 header 注入。
func SanitizeHeaderFilename(name string) string {
	return strings.NewReplacer("\r", "", "\n", "", "\"", "'").Replace(name)
}
