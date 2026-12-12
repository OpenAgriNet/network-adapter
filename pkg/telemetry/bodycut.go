package telemetry

import (
	"fmt"
	"strings"
)

// CutToSize keeps the first limit bytes of a body and says how much was dropped,
// so one large body cannot bloat a span or an audit record.
func CutToSize(body string, limit int) string {
	if len(body) <= limit {
		return body
	}
	kept := strings.ToValidUTF8(body[:limit], "")
	return fmt.Sprintf("%s ...[cut, %d more bytes]", kept, len(body)-limit)
}
