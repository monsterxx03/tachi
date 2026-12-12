package tui

import (
	"github.com/charmbracelet/glamour"
)

// tachiGlamourStyleJSON is a custom Glamour theme harmonized with Tachi's
// Catppuccin Macchiato palette. Document margin is 0 so ChatView controls
// exact horizontal alignment consistently across static and streaming renders.
var tachiGlamourStyleJSON = []byte(`{
  "document": {
    "block_prefix": "",
    "block_suffix": "",
    "color": "#CAD3F5",
    "margin": 0
  },
  "block_quote": {
    "indent": 1,
    "indent_token": "│ ",
    "color": "#A5ADCB",
    "italic": true
  },
  "paragraph": {},
  "list": {
    "level_indent": 2
  },
  "heading": {
    "block_suffix": "\n",
    "color": "#8AADF4",
    "bold": true
  },
  "h1": {
    "prefix": "▌ ",
    "color": "#8AADF4",
    "bold": true
  },
  "h2": {
    "prefix": "## ",
    "color": "#B7BDF8",
    "bold": true
  },
  "h3": {
    "prefix": "### ",
    "color": "#7DC4E4",
    "bold": true
  },
  "h4": {
    "prefix": "#### ",
    "color": "#8BD5CA",
    "bold": true
  },
  "h5": {
    "prefix": "##### ",
    "color": "#A6DA95",
    "bold": true
  },
  "h6": {
    "prefix": "###### ",
    "color": "#A5ADCB",
    "bold": true
  },
  "text": {},
  "strikethrough": {
    "crossed_out": true,
    "color": "#6E738D"
  },
  "emph": {
    "italic": true,
    "color": "#B8C0E0"
  },
  "strong": {
    "bold": true,
    "color": "#F4DBD6"
  },
  "hr": {
    "color": "#494D64",
    "format": "\n────────────────────────────────────\n"
  },
  "item": {
    "block_prefix": "• "
  },
  "enumeration": {
    "block_prefix": ". "
  },
  "task": {
    "ticked": "[✓] ",
    "unticked": "[ ] "
  },
  "link": {
    "color": "#7DC4E4",
    "underline": true
  },
  "link_text": {
    "color": "#8AADF4",
    "bold": true
  },
  "image": {
    "color": "#C6A0F6",
    "underline": true
  },
  "image_text": {
    "color": "#8087A2",
    "format": "Image: {{.text}} →"
  },
  "code": {
    "prefix": " ",
    "suffix": " ",
    "color": "#F5A97F",
    "background_color": "#2A2D40"
  },
  "code_block": {
    "color": "#CAD3F5",
    "margin": 1,
    "chroma": {
      "text": { "color": "#CAD3F5" },
      "error": { "color": "#ED8796", "background_color": "#342029" },
      "comment": { "color": "#6E738D", "italic": true },
      "comment_preproc": { "color": "#C6A0F6" },
      "keyword": { "color": "#C6A0F6" },
      "keyword_reserved": { "color": "#C6A0F6" },
      "keyword_namespace": { "color": "#8BD5CA" },
      "keyword_type": { "color": "#EED49F" },
      "operator": { "color": "#89DCEB" },
      "punctuation": { "color": "#939AB7" },
      "name": { "color": "#CAD3F5" },
      "name_builtin": { "color": "#ED8796" },
      "name_tag": { "color": "#8AADF4" },
      "name_attribute": { "color": "#EED49F" },
      "name_class": { "color": "#EED49F" },
      "name_constant": { "color": "#F5A97F" },
      "name_decorator": { "color": "#F5A97F" },
      "name_exception": { "color": "#ED8796" },
      "name_function": { "color": "#8AADF4" },
      "name_other": { "color": "#CAD3F5" },
      "literal": { "color": "#F5A97F" },
      "literal_number": { "color": "#F5A97F" },
      "literal_date": { "color": "#F5A97F" },
      "literal_string": { "color": "#A6DA95" },
      "literal_string_escape": { "color": "#F5BDE6" },
      "generic_deleted": { "color": "#ED8796" },
      "generic_emph": { "italic": true },
      "generic_inserted": { "color": "#A6DA95" },
      "generic_strong": { "bold": true },
      "generic_subheading": { "color": "#8AADF4" },
      "background": { "background_color": "#1E2030" }
    }
  },
  "table": {
    "center_separator": "┼",
    "column_separator": "│",
    "row_separator": "─"
  },
  "definition_list": {},
  "definition_term": {
    "color": "#8AADF4",
    "bold": true
  },
  "definition_description": {
    "block_prefix": "\n→ "
  },
  "html_block": {},
  "html_span": {}
}`)

func newTachiMarkdownRenderer(wrapWidth int) *glamour.TermRenderer {
	if wrapWidth < 20 {
		wrapWidth = 20
	}
	md, err := glamour.NewTermRenderer(
		glamour.WithStylesFromJSONBytes(tachiGlamourStyleJSON),
		glamour.WithWordWrap(wrapWidth),
	)
	if err != nil {
		// Fallback to built-in dark style if custom theme ever fails to parse.
		md, _ = glamour.NewTermRenderer(
			glamour.WithStandardStyle("dark"),
			glamour.WithWordWrap(wrapWidth),
		)
	}
	return md
}
