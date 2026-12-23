package artifacts

import (
	_ "embed"
	"strings"

	"github.com/ZunbaRan/lanoffice/pkg/artifacts/canvascore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/designcore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/docscore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/dscore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/sheetscore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/slidescore"
	"github.com/ZunbaRan/lanoffice/pkg/artifacts/wbcore"
)

//go:embed verify_ui/index.html
var embeddedVerifyHTML string

const (
	BuiltinModuleID      = "lanoffice-artifacts"
	BuiltinModuleVersion = "0.1.0"
)

// EditorHTMLForType returns the self-owned single-file Chinese 4-skin Web editor
// HTML for one of the 7 Studio artifact types.
func EditorHTMLForType(artType string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(artType)) {
	case TypeDocs:
		return docscore.EditorHTML(), true
	case TypeSheets:
		return sheetscore.EditorHTML(), true
	case TypeWhiteboard:
		return wbcore.EditorHTML(), true
	case TypeCanvas:
		return canvascore.EditorHTML(), true
	case TypeDesign:
		return designcore.EditorHTML(), true
	case TypeSlides:
		return slidescore.EditorHTML(), true
	case TypeDesignSystem:
		return dscore.EditorHTML(), true
	case TypeVerify:
		return embeddedVerifyHTML, true
	default:
		return "", false
	}
}
