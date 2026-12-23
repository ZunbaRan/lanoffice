package canvascore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLintAndFixAutoGroupsCardsAndBindsRightEdgeArrows(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "db", "canvas"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db", "elements"), 0o755); err != nil {
		t.Fatal(err)
	}

	meta := map[string]any{
		"v":     1,
		"title": "交易方关系图",
		"order": []string{"board_bg", "hdr_bg", "hdr_title", "card_team", "card_team_bar", "card_team_title", "card_reg", "card_reg_title", "arr_1"},
	}
	if err := writeJSONDoc(filepath.Join(dir, "db", "canvas", "meta.json"), meta); err != nil {
		t.Fatal(err)
	}

	rawElems := []map[string]any{
		{"id": "board_bg", "type": "geo", "geo": "rectangle", "x": 20.0, "y": 20.0, "w": 1280.0, "h": 760.0, "fill": "solid", "customFill": "#ffffff", "label": ""},
		{"id": "hdr_bg", "type": "geo", "geo": "rectangle", "x": 60.0, "y": 40.0, "w": 1160.0, "h": 72.0, "fill": "solid", "customFill": "#0f2537", "label": ""},
		{"id": "hdr_title", "type": "text", "x": 96.0, "y": 56.0, "w": 420.0, "h": 38.0, "text": "交易方关系图"},
		{"id": "card_team", "type": "geo", "geo": "rectangle", "x": 100.0, "y": 220.0, "w": 320.0, "h": 110.0, "fill": "solid", "customFill": "#dff3ee", "label": ""},
		{"id": "card_team_bar", "type": "geo", "geo": "rectangle", "x": 100.0, "y": 220.0, "w": 5.0, "h": 110.0, "fill": "solid", "customFill": "#0f766e", "label": ""},
		{"id": "card_team_title", "type": "text", "x": 122.0, "y": 255.0, "w": 260.0, "h": 30.0, "text": "项目组"},
		{"id": "card_reg", "type": "geo", "geo": "rectangle", "x": 760.0, "y": 380.0, "w": 320.0, "h": 110.0, "fill": "solid", "customFill": "#dff3ee", "label": ""},
		{"id": "card_reg_title", "type": "text", "x": 782.0, "y": 415.0, "w": 260.0, "h": 30.0, "text": "经营者集中申报"},
		{
			"id": "arr_1", "type": "arrow", "x": 0.0, "y": 0.0,
			"start": map[string]any{"x": 424.0, "y": 275.0},
			"end":   map[string]any{"x": 756.0, "y": 435.0},
			"bend":  18.0, "routing": "curved", "color": "green", "label": "合规审查 / 申报支持",
			"startBinding": nil, "endBinding": nil,
		},
	}
	for _, el := range rawElems {
		id := el["id"].(string)
		if err := writeJSONDoc(filepath.Join(dir, "db", "elements", id+".json"), el); err != nil {
			t.Fatal(err)
		}
	}

	res, err := LintAndFix(dir, true)
	if err != nil {
		t.Fatalf("LintAndFix failed: %v", err)
	}
	if fc, _ := res["fixedCount"].(int); fc < 4 {
		t.Fatalf("expected fixedCount >= 4, got %#v", res)
	}

	_, _, elems, err := loadDiskCanvasElements(dir)
	if err != nil {
		t.Fatal(err)
	}
	if locked, _ := elems["board_bg"]["lockedBackground"].(bool); !locked {
		t.Fatalf("expected board_bg lockedBackground=true, got %#v", elems["board_bg"])
	}
	teamGroup := strVal(elems["card_team"], "groupId")
	if teamGroup == "" || strVal(elems["card_team_bar"], "groupId") != teamGroup || strVal(elems["card_team_title"], "groupId") != teamGroup {
		t.Fatalf("expected card_team compound pieces grouped together, got team=%q bar=%q title=%q",
			teamGroup, strVal(elems["card_team_bar"], "groupId"), strVal(elems["card_team_title"], "groupId"))
	}
	hdrGroup := strVal(elems["hdr_bg"], "groupId")
	if hdrGroup == "" || strVal(elems["hdr_title"], "groupId") != hdrGroup {
		t.Fatalf("expected header banner pieces grouped together, got bg=%q title=%q", hdrGroup, strVal(elems["hdr_title"], "groupId"))
	}

	sb, _ := elems["arr_1"]["startBinding"].(map[string]any)
	eb, _ := elems["arr_1"]["endBinding"].(map[string]any)
	if strVal(sb, "shapeId") != "card_team" || strVal(sb, "side") != "right" {
		t.Fatalf("expected arr_1 startBinding on card_team right edge, got %#v", sb)
	}
	if strVal(eb, "shapeId") != "card_reg" || strVal(eb, "side") != "left" {
		t.Fatalf("expected arr_1 endBinding on card_reg left edge, got %#v", eb)
	}

	docs := map[string]string{}
	metaBytes, _ := json.Marshal(meta)
	docs["canvas/meta"] = string(metaBytes)
	for id, el := range elems {
		b, _ := json.Marshal(el)
		docs["elements/"+id] = string(b)
	}
	svgBytes, err := ExportSVG(docs)
	if err != nil {
		t.Fatalf("ExportSVG failed: %v", err)
	}
	svg := string(svgBytes)
	// Right edge of card_team (100+320+4 = 424.0) and left edge of card_reg (760-4 = 756.0)
	if !strings.Contains(svg, "M 424.0 275.0") || !strings.Contains(svg, "756.0 435.0") {
		t.Fatalf("expected ExportSVG to honor right/left pinned sides, got:\n%s", svg)
	}
}
