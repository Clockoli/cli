package ai

// GenericSupport describes reviewed format support. It never grants a read.
type GenericSupport struct {
	// FixtureOnly marks structural examples with no verified native shape.
	FixtureOnly                                                    bool
	Name                                                           string
	Selectable                                                     bool
	Session, Instruction, NativeRequest, Model, Counters, Duration bool
	Origin                                                         string
}
type registration struct {
	parser  Parser
	support GenericSupport
}

var reviewed = []registration{
	{Kimi{}, GenericSupport{Name: "kimi", Selectable: true, Session: true, Instruction: true, Counters: true, Duration: true, Origin: "shell-history"}},
	{KiloCode{}, GenericSupport{Name: "kilocode", Selectable: true, Session: true, Instruction: true, Counters: true, Origin: "resume-feedback"}},
	{Crush{}, GenericSupport{Name: "crush", Selectable: true, Session: true, Instruction: true, NativeRequest: true, Model: true, Origin: "probable-only"}},
	{Droid{}, GenericSupport{Name: "droid", Selectable: true, Origin: "probable-only", NativeRequest: true, Session: true, Instruction: true, Model: true, Counters: true}},
	{ClineCLI{}, GenericSupport{Name: "cline-cli", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, NativeRequest: true, Model: true, Counters: true}},
	{CursorAgent{}, GenericSupport{Name: "cursor-agent", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, Model: true}},
	{Forge{}, GenericSupport{Name: "forge", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, Model: true, Counters: true}},
	{MistralVibe{}, GenericSupport{Name: "mistral-vibe", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, Model: true, Counters: true}},
	{Codebuff{}, GenericSupport{Name: "codebuff", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, NativeRequest: true}},
	{OMP{}, GenericSupport{Name: "omp", Selectable: true, Origin: "probable-only", Session: true, Instruction: true, NativeRequest: true, Model: true, Counters: true}},
	{CodeWhale{}, GenericSupport{Name: "codewhale", FixtureOnly: true, Selectable: true, Session: true, Model: true, Counters: true, Instruction: true, Origin: "probable-only"}},
	{Devin{}, GenericSupport{Name: "devin", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{IBMBob{}, GenericSupport{Name: "ibm-bob", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Counters: true, Origin: "probable-only"}},
	{KimiCode{}, GenericSupport{Name: "kimi-code", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Counters: true, Duration: true, Origin: "probable-only"}},
	{LingTaiTUI{}, GenericSupport{Name: "lingtai-tui", FixtureOnly: true, Selectable: true, Session: true, Counters: true, Model: true, Origin: "usage-only"}},
	{Mux{}, GenericSupport{Name: "mux", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{OpenDesign{}, GenericSupport{Name: "open-design", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{QuickDesk{}, GenericSupport{Name: "quickdesk", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{Warp{}, GenericSupport{Name: "warp", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{Zed{}, GenericSupport{Name: "zed", FixtureOnly: true, Selectable: true, Session: true, Instruction: true, Origin: "probable-only"}},
	{Zerostack{}, GenericSupport{Name: "zerostack", Selectable: true, Session: true, Instruction: true, Model: true, Counters: true, Origin: "probable-only"}},
	{ZCode{}, GenericSupport{Name: "zcode", Selectable: true, Session: true, Instruction: true, Model: true, Counters: true, Origin: "probable-only"}},
}

func GenericFormat(name, format string) bool {
	p, err := selectedProfile(name)
	if err != nil {
		return false
	}
	for _, s := range p.Sources {
		if format == "" || s.format() == format {
			return true
		}
	}
	return false
}

func GenericProviders() []GenericSupport {
	var result []GenericSupport
	for _, r := range reviewed {
		result = append(result, r.support)
	}
	return result
}

func selectedProfile(name string) (genericProfile, error) {
	for _, r := range reviewed {
		if r.support.Name == name && r.support.Selectable {
			for _, p := range genericProfiles {
				if p.Parser.Name() == r.parser.Name() {
					return p, nil
				}
			}
		}
	}
	return genericProfile{}, errGenericObservation
}
