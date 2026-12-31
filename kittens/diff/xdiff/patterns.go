// The function name patterns of the builtin diff drivers, based on the patterns used in git

package xdiff

var drivers = map[string]TitleFinder{
	"ada":      compile_patterns("!^(.*[ \t])?(is[ \t]+new|renames|is[ \t]+separate)([ \t].*)?$\n!^[ \t]*with[ \t].*$\n^[ \t]*((procedure|function)[ \t]+.*)$\n^[ \t]*((package|protected|task)[ \t]+.*)$", true),
	"bash":     compile_patterns("^[ \t]*((([a-zA-Z_][a-zA-Z0-9_]*[ \t]*\\([ \t]*\\))|(function[ \t]+[a-zA-Z_][a-zA-Z0-9_]*(([ \t]*\\([ \t]*\\))|([ \t]+)))).*$)", false),
	"bibtex":   compile_patterns("(@[a-zA-Z]{1,}[ \t]*\\{{0,1}[ \t]*[^ \t\"@',\\\\#}{~%]*).*$", false),
	"cpp":      compile_patterns("!^[ \t]*[A-Za-z_][A-Za-z_0-9]*:[[:space:]]*($|/[/*])\n^((::[[:space:]]*)?[A-Za-z_].*)$", false),
	"csharp":   compile_patterns("!(^|[ \t]+)(do|while|for|foreach|if|else|new|default|return|switch|case|throw|catch|using|lock|fixed)([ \t(]+|$)\n^[ \t]*(([][\\p{L}\\p{N}@_.](<[][\\p{L}\\p{N}@_, \t<>]+>)?)+([ \t]+([][\\p{L}\\p{N}@_.](<[][\\p{L}\\p{N}@_, \t<>]+>)?)+)+[ \t]*\\([^;]*)$\n^[ \t]*(([][\\p{L}\\p{N}@_.](<[][\\p{L}\\p{N}@_, \t<>]+>)?)+([ \t]+([][\\p{L}\\p{N}@_.](<[][\\p{L}\\p{N}@_, \t<>]+>)?)+)+[^;=:,()]*)$\n^[ \t]*(((static|public|internal|private|protected|new|unsafe|sealed|abstract|partial)[ \t]+)*(class|enum|interface|struct|record)[ \t]+.*)$\n^[ \t]*(namespace[ \t]+.*)$", false),
	"css":      compile_patterns("![:;][[:space:]]*$\n^[:[@.#]?[_a-z0-9].*$", true),
	"dts":      compile_patterns("!;\n!=\n^[ \t]*((/[ \t]*\\{|&?[a-zA-Z_]).*)", false),
	"elixir":   compile_patterns("^[ \t]*((def(macro|module|impl|protocol|p)?|test)[ \t].*)$", false),
	"fortran":  compile_patterns("!^([C*]|[ \t]*!)\n!^[ \t]*MODULE[ \t]+PROCEDURE[ \t]\n^[ \t]*((END[ \t]+)?(PROGRAM|MODULE|BLOCK[ \t]+DATA|([^!'\" \t]+[ \t]+)*(SUBROUTINE|FUNCTION))[ \t]+[A-Z].*)$", true),
	"fountain": compile_patterns("^((\\.[^.]|(int|ext|est|int\\.?/ext|i/e)[. ]).*)$", true),
	"golang":   compile_patterns("^[ \t]*(func[ \t]*.*(\\{[ \t]*)?)\n^[ \t]*(type[ \t].*(struct|interface)[ \t]*(\\{[ \t]*)?)", false),
	"html":     compile_patterns("^[ \t]*(<[Hh][1-6]([ \t].*)?>.*)$", false),
	"ini":      compile_patterns("^[ \t]*\\[[^]]+\\]", false),
	"java":     compile_patterns("!^[ \t]*(catch|do|for|if|instanceof|new|return|switch|throw|while)\n^[ \t]*(([a-z-]+[ \t]+)*(class|enum|interface|record)[ \t]+.*)$\n^[ \t]*(([A-Za-z_<>&][][?&<>.,A-Za-z_0-9]*[ \t]+)+[A-Za-z_][A-Za-z_0-9]*[ \t]*\\([^;]*)$", false),
	"kotlin":   compile_patterns("^[ \t]*(([a-z]+[ \t]+)*(fun|class|interface)[ \t]+.*)$", false),
	"markdown": compile_patterns("^ {0,3}#{1,6}[ \t].*", false),
	"matlab":   compile_patterns("^[[:space:]]*((classdef|function)[[:space:]].*)$|^(%%%?|##)[[:space:]].*$", false),
	"objc":     compile_patterns("!^[ \t]*(do|for|if|else|return|switch|while)\n^[ \t]*([-+][ \t]*\\([ \t]*[A-Za-z_][A-Za-z_0-9* \t]*\\)[ \t]*[A-Za-z_].*)$\n^[ \t]*(([A-Za-z_][A-Za-z_0-9]*[ \t]+)+[A-Za-z_][A-Za-z_0-9]*[ \t]*\\([^;]*)$\n^(@(implementation|interface|protocol)[ \t].*)$", false),
	"pascal":   compile_patterns("^(((class[ \t]+)?(procedure|function)|constructor|destructor|interface|implementation|initialization|finalization)[ \t]*.*)$\n^(.*=[ \t]*(class|record).*)$", false),
	"perl":     compile_patterns("^package .*\n^sub [\\p{L}\\p{N}_':]+[ \t]*(\\([^)]*\\)[ \t]*)?(:[^;#]*)?(\\{[ \t]*)?(#.*)?$\n^(BEGIN|END|INIT|CHECK|UNITCHECK|AUTOLOAD|DESTROY)[ \t]*(\\{[ \t]*)?(#.*)?$\n^=head[0-9] .*", false),
	"php":      compile_patterns("^[\t ]*(((public|protected|private|static|abstract|final)[\t ]+)*function.*)$\n^[\t ]*((((final|abstract)[\t ]+)?class|enum|interface|trait).*)$", false),
	"python":   compile_patterns("^[ \t]*((class|(async[ \t]+)?def)[ \t].*)$", false),
	"r":        compile_patterns("^[ \t]*([a-zA-z][a-zA-Z0-9_.]*[ \t]*(<-|=)[ \t]*function.*)$", false),
	"ruby":     compile_patterns("^[ \t]*((class|module|def)[ \t].*)$", false),
	"rust":     compile_patterns("^[\t ]*((pub(\\([^\\\\)]+\\))?[\t ]+)?((async|const|unsafe|extern([\t ]+\"[^\"]+\"))[\t ]+)?(struct|enum|union|mod|trait|fn|impl|macro_rules!)[< \t]+[^;]*)$", false),
	"scheme":   compile_patterns("^(\\(.*)$\n^[\t ]*(\\(((define|def(struct|syntax|class|method|rules|record|proto|alias)?)[-*/ \t]|(library|module|struct|class)[*+ \t]).*)$\n^  ?(\\([Dd][Ee][Ff].*)$", false),
	"swift":    compile_patterns("^[ \t]*((@[A-Za-z_][A-Za-z0-9_]*(\\([^()]*\\))?[ \t]+)*([a-z]+[ \t]+)*(func|init|deinit|subscript|class|struct|enum|protocol|extension|actor)[ \t(?!<].*)$", false),
	"tex":      compile_patterns("^(\\\\((sub)*section|chapter|part)\\*{0,1}\\{.*)$", false),
}
