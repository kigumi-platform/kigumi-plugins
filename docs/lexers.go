package main

import (
	. "github.com/alecthomas/chroma/v2" //nolint:revive,staticcheck // rules read as tables, as in chroma's own lexers
	"github.com/alecthomas/chroma/v2/lexers"
)

// Chroma has no lexer for the diagram languages docs draw, so these colour
// their source: enough to read it, not to check it.
func init() {
	lexers.Register(MustNewLexer(&Config{Name: "Mermaid", Aliases: []string{"mermaid"}, Filenames: []string{"*.mmd", "*.mermaid"}}, mermaidRules))
	lexers.Register(MustNewLexer(&Config{Name: "D2", Aliases: []string{"d2"}, Filenames: []string{"*.d2"}}, d2Rules))
}

// rule colours what pattern matches; the first rule that matches wins.
func rule(pattern string, as Emitter) Rule { return Rule{Pattern: pattern, Type: as} }

func mermaidRules() Rules {
	return Rules{"root": {
		rule(`%%[^\n]*`, Comment),
		rule(`"[^"\n]*"`, LiteralString),
		rule(`^([ \t]*)(flowchart|graph)([ \t]+)(TB|TD|BT|LR|RL)\b`, ByGroups(Text, Keyword, Text, KeywordConstant)),
		rule(`^([ \t]*)(direction)([ \t]+)(TB|TD|BT|LR|RL)\b`, ByGroups(Text, Keyword, Text, KeywordConstant)),
		rule(`^([ \t]*)(pie)([ \t]+)(title)([ \t]+)([^\n]+)`, ByGroups(Text, Keyword, Text, Keyword, Text, LiteralString)),
		rule(`^([ \t]*)(title|section|accTitle|accDescr)([ \t]+)([^\n]+)`, ByGroups(Text, Keyword, Text, LiteralString)),
		rule(`^([ \t]*)(participant|actor)([ \t]+)(\w+)([ \t]+)(as)([ \t]+)([^\n]+)`, ByGroups(Text, Keyword, Text, Text, Text, Keyword, Text, LiteralString)),
		rule(`^([ \t]*)(classDef)([ \t]+)(\w+)`, ByGroups(Text, Keyword, Text, NameClass)),
		rule(`^([ \t]*)(flowchart|graph|sequenceDiagram|classDiagram|stateDiagram(?:-v2)?|erDiagram|gantt|pie|mindmap|timeline|journey|gitGraph|quadrantChart|requirementDiagram|sankey-beta|xychart-beta|block-beta|packet-beta|architecture-beta|kanban|C4\w+)\b`,
			ByGroups(Text, Keyword)),
		rule(`^([ \t]*)(subgraph|end|participant|actor|create|destroy|activate|deactivate|autonumber|loop|alt|else|opt|par|and|critical|option|break|rect|box|note|Note|class|state|namespace|style|linkStyle|click|dateFormat|axisFormat|tickInterval|excludes|commit|branch|checkout|merge)\b(?![ \t]*[-=:(\[{])`,
			ByGroups(Text, Keyword)),
		rule(`(:::)(\w+)`, ByGroups(Punctuation, NameClass)),
		rule(`\b(fill|stroke|color|opacity|rx|ry|stroke-[a-z]+|font-[a-z]+)(:)([^,;\n]+)`, ByGroups(NameAttribute, Punctuation, LiteralNumber)),
		// Relations of an entity diagram, then arrows of the others.
		rule(`(?:\|\||\|o|\}o|\}\|)(?:--|\.\.)(?:o\{|\|\{|\|\||o\|)`, OperatorWord),
		rule(`(?:<\||<<|<|\*)?(?:-\.+-|[-=]{2,}|~{3,}|\.\.)(?:>>|\|>|>|[xo)](?=\s))?|-(?:>>|>|[x)](?=\s|\w))`, OperatorWord),
		rule(`(\|)([^|\n]+)(\|)`, ByGroups(Punctuation, LiteralString, Punctuation)),
		rule(`([\[({]+)([^\[\](){}"\n]+)([\])}]+)`, ByGroups(Punctuation, LiteralString, Punctuation)),
		rule(`(:)([ \t]*)(\d+(?:\.\d+)?)(?=[ \t]*$)`, ByGroups(Punctuation, Text, LiteralNumber)),
		rule(`(:)([ \t]+)([^\n]+)`, ByGroups(Punctuation, Text, LiteralString)),
		rule(`\d+(?:[-:.]\d+)*[a-z]*\b`, LiteralNumber),
		rule(`[^\W\d]\w*(?:-\w+)*`, Text),
		// A line's end alone, so the rules for its start see the next one.
		rule(`\n|[^\S\n]+|.`, Text),
	}}
}

func d2Rules() Rules {
	return Rules{"root": {
		rule(`#[^\n]*`, Comment),
		rule(`(\|+)(\w*)(\s[\s\S]*?)(\1)`, ByGroups(Punctuation, Keyword, LiteralString, Punctuation)),
		rule(`"(?:\\.|[^"\\\n])*"|'(?:''|[^'\n])*'`, LiteralString),
		rule(`\$\{[^}\n]*\}`, NameVariable),
		rule(`<-+>|<-+|-+>|-{2,}`, OperatorWord),
		rule(`\b(shape|label|icon|near|link|tooltip|width|height|direction|style|class|classes|vars|layers|scenarios|steps|constraint|source-arrowhead|target-arrowhead|grid-(?:rows|columns|gap)|fill|stroke|opacity|bold|italic|animated|shadow|multiple|stroke-(?:width|dash)|border-radius|font-(?:size|color))(?=[ \t]*[:.{])`,
			NameAttribute),
		rule(`(:)([ \t]*)(\d+(?:\.\d+)?|true|false|null)(?=[ \t]*(?:[;}\n]|$))`, ByGroups(Punctuation, Text, KeywordConstant)),
		rule(`(:)([ \t]*)([^\s{}|"'#;$][^{}|"'#;$\n]*)`, ByGroups(Punctuation, Text, LiteralString)),
		rule(`\w+(?:[-. ]\w+)*(?=[ \t]*[:{])`, NameTag),
		rule(`\w+(?:-\w+)*`, Text),
		rule(`\s+|.`, Text),
	}}
}
