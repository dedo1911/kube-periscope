package kube

import (
	"regexp"
	"strings"
	"unicode"
)

// Likely credentials in free text: logs, events, status messages. It is best
// effort, by the shape of the text: a secret that looks like any other word
// is not found. When in doubt it hides too much rather than too little.

// redactedMark takes the place of what was hidden.
const redactedMark = "[REDACTED]"

var (
	pemBeginRe = `-{4,5} ?BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)? ?-{4,5}`
	pemEndRe   = `-{4,5} ?END (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)? ?-{4,5}`
	pemRe      = regexp.MustCompile(`(?s)` + pemBeginRe + `.*?` + pemEndRe)
	pemOpenRe  = regexp.MustCompile(pemBeginRe + `.*`)
	pemCloseRe = regexp.MustCompile(`.*` + pemEndRe)
	keyBodyRe  = regexp.MustCompile(`[A-Za-z0-9+/=]{40,}|^\s*(?:[A-Za-z0-9+/=]*|(?:Proc-Type|DEK-Info|Version|Comment): .*)\s*$`)
	// keyLineRe is a full line of base64, as in the middle of a key.
	keyLineRe = regexp.MustCompile(`^\s*[A-Za-z0-9+/]{60,76}\s*$`)
	hexLineRe = regexp.MustCompile(`^\s*[0-9a-fA-F]+\s*$`)

	// user:password@ or token@ in a URL, also with a / or @ in the password.
	urlUserRe = regexp.MustCompile(`(\w*)(://)([^\s/?#:@"'<>]*)(:[^\s"'<>]*)?@`)
	urlPortRe = regexp.MustCompile(`^:\d{1,5}[/?#]`)
	// webSchemes are those whose paths often have an @ after a port.
	webSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "oci": true, "docker": true}
	// The same without a scheme, as drivers take it: user:password@host/db.
	oracleRe   = regexp.MustCompile(`(?i)(jdbc:[\w:]+:)([^\s/@"':]+/[^\s"']+)@`)
	bareUserRe = regexp.MustCompile(`([^\s:@/"'=(<>\[{,;]+):((?:/?[^\s"'<>/])[^\s"'<>]*)@(sha\d+:)?`)
	notUserRe  = regexp.MustCompile(`(?i)^(?:e?mail|mailto|from|to|cc|bcc|user|username|login|contact|owner|author|sips?|npm|pkg)$`)

	// longKeys name a secret wherever they are in a name; shortKeys only as a
	// word of their own (pass, but not bypass). See isSecretName.
	keyOf    = `account|private|secret|encryption|signing|master|shared|storage|license|client|auth|session|hmac|jwt|aes|webhook|ssh|app|api|access`
	longKeys = `(?:store|key)pass(?:word)?|pass(?:word|wd|phrase|code|key)|mfa[_-]?code|secret|token|(?:` + keyOf + `)[_-]?key|` +
		`client[_-]key[_-]data|credential|signature|connection[_-]?string|dockerconfigjson|authorization|bearer|session[_-]?id|mnemonic`
	shortKeys = `pass|pwd|auth|sig|jwt|cookie|psk|otp`
	keyWordRe = regexp.MustCompile(`(?i)(` + longKeys + `)|(?:` + shortKeys + `)`)
	passRe    = regexp.MustCompile(`(?i)pass|pwd`)

	// pairRe is any name with a value; redactLine tells which are secret.
	pairRe = regexp.MustCompile(`([\w.-]+)(\\*["'])?(?:\[[^\[\]\s]{1,40}\]|\])?(\s*)(:=|=>|->|=|:)([ \t]*)`)
	// beforeKeyRe and beforeIsRe find names of more words: "secret access
	// key: x", "API key provided: x", "password is: x".
	beforeKeyRe = regexp.MustCompile(`(?i)(?:^|[^\w])(?:` + keyOf + `)\s+$`)
	secretWords = `(?:` + longKeys + `|(?:` + keyOf + `)\s+key)s?`
	beforeIsRe  = regexp.MustCompile(`(?i)` + secretWords + `\s+$`)
	isRe        = regexp.MustCompile(`(?i)(` + secretWords + `)\s+(?:is|was|set to|changed to)\s+`)
	endsIsRe    = regexp.MustCompile(`(?i)` + secretWords + `\s+(?:is|was)$`)

	flagRe   = regexp.MustCompile(`(?:^|[\s"'\[,])(--?[A-Za-z][\w-]*)(["']?(?:\s*,\s*|\s+))("[^"]*"|'[^']*'|[^\s"',\]-][^\s"',\]]*)`)
	quotedRe = regexp.MustCompile(`(?i)(\bidentified by|identified with \S+ by|\b(?:pass(?:word|wd|phrase)|token|api[ _-]?key)(?: for \S+ =)?)(\s+)("[^"]+"|'[^']+')`)
	// randomRe is a password or token after its name alone: only when it looks like one.
	randomRe = regexp.MustCompile(`(?i)(\b(?:pass(?:word|wd)?|token|api[ _-]?key|master[_-]?key)\s+)([^\s"']{6,})`)
	toolRe   = regexp.MustCompile(`(\b(?:requirepass|masterauth|storepass|keypass|sshpass\s+-p|redis-cli(?:\s+-[hpn]\s+\S+)*\s+-a|AUTH\s+default)\s*)([^\s"']+)`)
	mysqlCli = regexp.MustCompile(`(\b(?:mysql\w*|mariadb[\w-]*)(?:\s+-[^\sp]\S*)*\s+-p)([^\s"']+)`)
	queryRe  = regexp.MustCompile(`[?&](?:key|code)=([^&\s"'<>]+)`)
	curlRe   = regexp.MustCompile(`((?:\s-u|--user)[\s=]*["']?)([^\s:"']*[A-Za-z][^\s:"']*:[^\s"']+)`)
	xmlRe    = regexp.MustCompile(`<([\w:.-]+)(?:\s[^<>]*)?>(?:<!\[CDATA\[)?([^<]+)<?`)
	// A name and its value side by side, as in the variables of a container.
	namedRe   = regexp.MustCompile(`(?i)\b(?:name|key)\\*["']?\s*[:=]\s*\\*["']?([\w.-]+)\\*["']?[\s,]*\\*["']?\bvalue\\*["']?\s*[:=][ \t]*`)
	valueName = regexp.MustCompile(`(?i)value\\*["']\s*:\s*\\*["']([^"'\\]+)\\*["']\s*,\s*\\*["'](?:name|key)\\*["']\s*:\s*\\*["']([\w.-]+)`)
	goEnvRe   = regexp.MustCompile(`\{([\w.-]+) (\S+) (?:<nil>|nil|&|0x)`)

	schemeRe   = regexp.MustCompile(`(?i)\b((?:bearer|basic)\s+)([\w.~+/-]{8,}=*)`)
	settingRe  = regexp.MustCompile(`^[A-Za-z]+_[A-Za-z_]+=$`)
	mixedRe    = regexp.MustCompile(`[0-9=]|[a-z][A-Z]|[A-Z]{2}`)
	nextPairRe = regexp.MustCompile(`&[\w.-]+=|[,;]\s*\\*["']?[\w.-]+\\*["']?\s*[=:]`)
	nextWordRe = regexp.MustCompile(`\s[\w.-]+\s*=`)
	innerKeyRe = regexp.MustCompile(`^\{\s*(?:\}|\\*["']?[\w.-]+\\*["']?\s*[=:])`)
	listRe     = regexp.MustCompile(`^\[[^\]]*\](?:$|[\s,}\])])`)
	blockRe    = regexp.MustCompile(`^[|>][+-]?\d*[+-]?\s*$`)
	mappingRe  = regexp.MustCompile(`^\s*(?:- )*["']?[\w./-]+["']?\s*:(?:\s|$)`)
	// goTypeRe is what go-spew writes before a value.
	goTypeRe = regexp.MustCompile(`^(?:\(\*?[\w.\[\]*]+\)\s*)(?:\((?:len|cap)=\d+(?: cap=\d+)?\)\s*)?`)
	// hiddenRe is a value hidden by an earlier rule.
	hiddenRe = regexp.MustCompile(`^b?\\*["']?\[REDACTED\](?:\\+n)*(?:$|[^\w\\]|\\+["'])`)
	// notValueRe is a placeholder or a reference, not a secret.
	notValueRe = regexp.MustCompile(`(?i)^(?:<(?:redacted|hidden|masked|sensitive|unknown|unset|nil|none|empty|set to the key)\b[^>]*>|` +
		`[*•]{3,}|\$\{\w+\}|\$\(\w+\)|\{\{[^}]*\}\})`)
	// nothingRe is a value that says whether there is a secret, not which.
	nothingRe = regexp.MustCompile(`(?i)^(?:yes|no|true|false|null|nil|none|undefined)(?:[)\]},;"'.\\]|\s*$)`)

	tokenRes = []*regexp.Regexp{
		regexp.MustCompile(`\beyJ[\w-]{8,}(?:\.[\w-]*)+|\beyJ[\w-]{30,}`),                                                      // JWT, also cut short
		regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}\b`),                                                          // AWS
		regexp.MustCompile(`\bAIza[\w-]{35}|\bya29\.[\w-]{10,}|\bGOCSPX-[\w-]{10,}`),                                           // Google
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_\w{20,}`),                                                // GitHub
		regexp.MustCompile(`\bgl(?:pat|rt|dt|cbt|ptt|agent)-[\w-]{20,}`),                                                       // GitLab
		regexp.MustCompile(`\bxox[a-z]-[\w-]{10,}|\bxapp-[\w-]{10,}`),                                                          // Slack
		regexp.MustCompile(`hooks\.slack\.com/(?:services|workflows)/[\w/-]+`),                                                 //
		regexp.MustCompile(`\b[srp]k_(?:live|test)_\w{10,}|\bwhsec_[\w+/=]{16,}`),                                              // Stripe
		regexp.MustCompile(`\bsk-[\w-]{20,}`),                                                                                  // OpenAI, Anthropic
		regexp.MustCompile(`\bnpm_[A-Za-z0-9]{30,}|\bpypi-[\w-]{30,}|\bdckr_pat_[\w-]+`),                                       // registries
		regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}|\bdo[opr]_v1_[0-9a-f]{32,}`),                                                 // Hugging Face, DigitalOcean
		regexp.MustCompile(`\bhv[sbr]\.[\w-]{20,}|\bSG\.[\w-]{16,}\.[\w-]{16,}`),                                               // Vault, SendGrid
		regexp.MustCompile(`discord(?:app)?\.com/api/webhooks/[\w/-]+|office\.com/webhook\w*/[\w@/-]+|\bbot\d{6,}:[\w-]{30,}`), // Discord, Teams, Telegram
		regexp.MustCompile(`\bbase64:[\w+/-]{16,}={0,2}`),                                                                      // Laravel
		regexp.MustCompile(`\bAGE-SECRET-KEY-1[0-9A-Z]{20,}`),                                                                  // age
	}
)

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

var (
	// proseWords are what follows "token:" or "secret:" in an error, not in a
	// setting: "failed to refresh token: context deadline exceeded". They are
	// not looked at after a = nor for passwords.
	proseWords = wordSet(`access bad cannot configmap connection context could couldn't decryption denied deserialize dial disabled empty enabled eof
		error exit expected expired expires failed failure false forbidden found get illegal incorrect invalid malformed mismatch missing must nil no none not
		null open operation optional permission post put read record refused request required rpc secret secrets signature should status the timeout token
		true unable unauthorized undefined unexpected unknown unmarshal unset unsupported verification wrong x509 yes`)
	// isWords are what follows "the password is", when it is not told.
	isWords = wordSet(`a an already being changed correct created deleted empty enabled disabled expired for found from ignored in incorrect invalid issued
		longer missing mounted no not now null ok only optional read rejected required revoked rotated set still stored synced the too unset updated used
		using valid wrong`)
	// flagWords are what follows a --token that is only spoken of.
	flagWords = wordSet(`and are cannot flag for has in is must not option or requires should to was with without`)

	// tailWords may follow the name of any secret, as in password-old.
	tailWords = wordSet(`hash value base64 b64 text old new primary secondary prod production staging stage dev test replica master main root admin
		default current previous next backup ro rw`)
	// otherWords end the name of something about a secret, not of the secret.
	otherWords = wordSet(`file files path dir name names type types count length len size ttl expiry expires expiration exp in at timeout interval period
		duration policy url uri endpoint host port enabled disabled required optional limit max min version ref refs reference provider store manager
		issuer audience age format header field mount namespace index status state error errors kind class label prefix suffix algorithm alg method mode
		scope scopes rotation usage used remaining total backend controller service server user username email realm domain time`)
	// valueWords hold the secret in {"password": {"value": …}}.
	valueWords = wordSet(`value val data stringdata plaintext plain text content raw string`)
	saidWords  = wordSet(`is was provided value used given set supplied received`)
)

// isSecretName reports whether a name is that of a secret: password,
// DB_PASSWORD_PROD, dbPassword, apiKeys; but not tokenizer, secretName or
// token_count.
func isSecretName(name string) bool {
	for _, ix := range keyWordRe.FindAllStringSubmatchIndex(name, -1) {
		long, rest := ix[2] >= 0, name[ix[1]:]
		if !long && ix[0] > 0 {
			c, last := name[ix[0]], name[ix[0]-1]
			if strings.IndexByte("_-.", last) < 0 && !(c >= 'A' && c <= 'Z' && last >= 'a' && last <= 'z') {
				continue
			}
		}
		if rest != "" && (rest[0] == 's' || rest[0] == 'S') {
			rest = rest[1:]
		}
		if rest == "" {
			return true
		}
		upper := name[ix[1]-1] >= 'A' && name[ix[1]-1] <= 'Z'
		camel := rest[0] >= 'A' && rest[0] <= 'Z' && !upper
		if !camel && strings.IndexByte("_-.0123456789", rest[0]) < 0 {
			continue // another word
		}
		i := strings.LastIndexAny(rest, "_-.") + 1
		if i == 0 || rest[i:] != strings.ToUpper(rest[i:]) {
			for j := len(rest) - 1; j > i; j-- {
				if rest[j] >= 'A' && rest[j] <= 'Z' {
					i = j
					break
				}
			}
		}
		last := strings.ToLower(rest[i:])
		switch {
		case tailWords[last], strings.Trim(last, "0123456789") == "":
			return true
		case !long || rest[0] == '-' || otherWords[last]: // token-refresher is a program
			continue
		}
		return true
	}
	return false
}

// looksRandom reports whether a word may be a token rather than a word.
func looksRandom(w string) bool {
	w = strings.Trim(w, `.,:;()[]{}"'`)
	return len(w) >= 6 && strings.ContainsAny(w, "0123456789") && strings.IndexFunc(w, unicode.IsLetter) >= 0 && w[0] != '/' && !strings.HasPrefix(w, redactedMark)
}

// Redact hides the likely credentials in a text, and says how many. The text
// must be free of control sequences, which could hide them from it.
func Redact(s string) (string, int) {
	n := 0
	// each replaces the group g of the matches; keep, if set, leaves some.
	each := func(re *regexp.Regexp, g int, keep func(m []string) bool) {
		var b strings.Builder
		last := 0
		for _, ix := range re.FindAllStringSubmatchIndex(s, -1) {
			var m []string
			for i := 0; i < len(ix); i += 2 {
				if ix[i] < 0 {
					m = append(m, "")
				} else {
					m = append(m, s[ix[i]:ix[i+1]])
				}
			}
			if strings.HasPrefix(strings.TrimLeft(m[g], `\"'`), "[REDACTED") || keep != nil && keep(m) {
				continue
			}
			b.WriteString(s[last:ix[2*g]] + redactedMark)
			last = ix[2*g+1]
			n++
		}
		s = b.String() + s[last:]
	}

	each(pemRe, 0, nil)
	var k int
	s, k = redactKeyParts(s)
	n += k

	s, k = redactURLs(s)
	n += k
	s, k = redactNamed(s)
	n += k
	each(valueName, 1, func(m []string) bool { return !isSecretName(m[2]) })
	each(goEnvRe, 2, func(m []string) bool { return !isSecretName(m[1]) })
	s, k = redactPairs(s)
	n += k
	s, k = redactSaid(s)
	n += k
	each(flagRe, 3, func(m []string) bool {
		return !isSecretName(m[1]) || flagWords[strings.ToLower(m[3])] || notValueRe.MatchString(m[3])
	})
	each(quotedRe, 3, func(m []string) bool { return notValueRe.MatchString(strings.Trim(m[3], `"'`)) })
	each(randomRe, 2, func(m []string) bool { return !looksRandom(m[2]) || strings.HasPrefix(m[2], "=") })
	each(queryRe, 1, func(m []string) bool { return !looksRandom(m[1]) })
	for _, re := range []*regexp.Regexp{toolRe, mysqlCli, curlRe} {
		each(re, 2, func(m []string) bool { return notValueRe.MatchString(m[2]) })
	}
	each(xmlRe, 2, func(m []string) bool {
		return !isSecretName(m[1]) || strings.TrimSpace(m[2]) == "" || notValueRe.MatchString(m[2])
	})
	each(schemeRe, 2, func(m []string) bool {
		return len(m[2]) < 20 && !mixedRe.MatchString(m[2]) || settingRe.MatchString(m[2]) // AUTH=basic NEXT_NAME=…
	})
	for _, re := range tokenRes {
		each(re, 0, nil)
	}
	return s, n
}

// redactURLs hides who a URL logs in as, and the password.
func redactURLs(s string) (string, int) {
	var b strings.Builder
	n := 0
	for {
		m := urlUserRe.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			break
		}
		user, password := s[m[6]:m[7]], ""
		if m[8] >= 0 {
			password = s[m[8]:m[9]]
		}
		// A port, not a password: the @ is further on, maybe of another URL.
		if port := urlPortRe.FindString(password); port != "" && webSchemes[strings.ToLower(s[m[2]:m[3]])] {
			b.WriteString(s[:m[8]+len(port)])
			s = s[m[8]+len(port):]
			continue
		}
		if password == "" && (user == "" || user == "git" || user == redactedMark) {
			b.WriteString(s[:m[1]])
		} else {
			b.WriteString(s[:m[5]] + redactedMark + "@")
			n++
		}
		s = s[m[1]:]
	}
	s = oracleRe.ReplaceAllStringFunc(b.String(), func(u string) string {
		n++
		return oracleRe.FindStringSubmatch(u)[1] + redactedMark + "@"
	})
	b.Reset()
	last := 0
	for _, ix := range bareUserRe.FindAllStringSubmatchIndex(s, -1) {
		if ix[6] >= 0 || ix[0] > 0 && strings.IndexByte("/@", s[ix[0]-1]) >= 0 || notUserRe.MatchString(s[ix[2]:ix[3]]) ||
			strings.Contains(s[ix[4]:ix[5]], "://") || strings.HasSuffix(s[ix[4]:ix[5]], redactedMark) {
			continue // the digest of an image, the path of a URL, an address
		}
		b.WriteString(s[last:ix[0]] + redactedMark)
		last = ix[5]
		n++
	}
	return b.String() + s[last:], n
}

// redactSaid hides the value in "the password is …".
func redactSaid(s string) (string, int) {
	var b strings.Builder
	n := 0
	for {
		m := isRe.FindStringIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String(), n
		}
		b.WriteString(s[:m[1]])
		s = s[m[1]:]
		w := firstWord(s)
		if isWords[strings.ToLower(strings.Trim(w, `.,:;()[]{}"'`))] {
			continue
		}
		line, _, _ := strings.Cut(s, "\n")
		if start, end := secretSpan(line, span{strict: true}); end > start {
			b.WriteString(s[:start] + redactedMark)
			s = s[end:]
			n++
		}
	}
}

// redactNamed hides the values beside a name: {"name": "DB_PASSWORD",
// "value": …}, also on the next line.
func redactNamed(s string) (string, int) {
	var b strings.Builder
	n := 0
	for {
		m := namedRe.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String(), n
		}
		b.WriteString(s[:m[1]])
		secret := isSecretName(s[m[2]:m[3]])
		s = s[m[1]:]
		if !secret {
			continue
		}
		line, _, _ := strings.Cut(s, "\n")
		if start, end := secretSpan(line, span{strict: true}); end > start {
			b.WriteString(s[:start] + redactedMark)
			s = s[end:]
			n++
		}
	}
}

// redactKeyParts hides what is left of a private key when its beginning or
// its end is not in the text: the last lines of a log start anywhere.
func redactKeyParts(s string) (string, int) {
	lines := strings.Split(s, "\n")
	hide := make([]bool, len(lines))
	n := 0
	for i, l := range lines {
		switch {
		case pemOpenRe.MatchString(l):
			n++
			lines[i] = pemOpenRe.ReplaceAllLiteralString(l, redactedMark)
			for j := i + 1; j < len(lines) && keyBodyRe.MatchString(lines[j]); j++ {
				hide[j] = true
			}
		case pemCloseRe.MatchString(l):
			n++
			lines[i] = pemCloseRe.ReplaceAllLiteralString(l, redactedMark)
			for j := i - 1; j >= 0 && !hide[j] && keyBodyRe.MatchString(lines[j]); j-- {
				hide[j] = true
			}
		}
	}
	body := func(i int) bool {
		return i < len(lines) && !hide[i] && keyLineRe.MatchString(lines[i]) && !hexLineRe.MatchString(lines[i])
	}
	for i := range lines {
		if !body(i) || !body(i+1) {
			continue
		}
		n++
		lines[i] = redactedMark
		for j := i + 1; j < len(lines) && strings.TrimSpace(lines[j]) != "" && keyBodyRe.MatchString(lines[j]); j++ {
			hide[j] = true
		}
	}
	if n == 0 {
		return s, 0
	}
	var out []string
	for i, l := range lines {
		if !hide[i] {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n"), n
}

// redactPairs hides the values of the names that tell of a secret, as in
// password=…, "token": "…" or a block of YAML.
func redactPairs(s string) (string, int) {
	n := 0
	lines := strings.Split(s, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		l, k, next := redactLine(lines[i])
		n += k
		out = append(out, l)
		if next == nextNone || i+1 == len(lines) {
			continue
		}
		in, rest := indentOf(lines[i]), i+1
		if next == nextBlock {
			for rest < len(lines) && (strings.TrimSpace(lines[rest]) == "" || indentOf(lines[rest]) > in) {
				rest++
			}
		} else {
			// The value alone in the next line, or a list of them. What has names
			// of its own is looked at as any other line.
			for rest < len(lines) && strings.TrimSpace(lines[rest]) != "" && !mappingRe.MatchString(lines[rest]) &&
				(rest == i+1 || strings.HasPrefix(strings.TrimSpace(lines[rest]), "- ") && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "- ")) {
				rest++
			}
			if word, _, _ := strings.Cut(strings.TrimSpace(lines[i+1]), " "); next == nextMaybe && proseWords[strings.ToLower(word)] {
				continue
			}
		}
		if rest == i+1 || rest == i+2 && strings.TrimSpace(lines[i+1]) == redactedMark {
			continue
		}
		at := in + 2
		if next != nextBlock {
			at = indentOf(lines[i+1])
		}
		out = append(out, strings.Repeat(" ", at)+redactedMark)
		n++
		i = rest - 1
	}
	return strings.Join(out, "\n"), n
}

func indentOf(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }

// What redactLine says of the line after it.
const (
	nextNone  = iota
	nextBlock // a YAML block with the secret
	nextValue // the value of a password
	nextMaybe // the value of another secret, or what went wrong with it
)

// redactLine hides the values in a line.
func redactLine(l string) (out string, n int, next int) {
	var b strings.Builder
	inner := -1 // how much of the line is left where an object of a secret ends
	for {
		m := pairRe.FindStringSubmatchIndex(l)
		if m == nil {
			b.WriteString(l)
			if endsIsRe.MatchString(l) {
				return b.String(), n, nextMaybe
			}
			return b.String(), n, nextNone
		}
		name, pre := l[m[2]:m[3]], l[:m[0]]
		quoted, space, sep, gap := m[4] >= 0, l[m[6]:m[7]], l[m[8]:m[9]], l[m[10]:m[11]]
		v, lower := l[m[1]:], strings.ToLower(name)
		first := b.Len() == 0 && strings.Trim(pre, " \t-") == ""
		secret := isSecretName(name)
		if !secret {
			switch {
			case lower == "key" || lower == "keys":
				secret = beforeKeyRe.MatchString(lastPart(pre))
			case saidWords[lower]:
				secret = beforeIsRe.MatchString(lastPart(pre))
			}
			secret = secret || inner >= 0 && len(l) > inner && valueWords[lower]
			name = lastPart(pre) + name
		}
		strict := passRe.MatchString(name)
		b.WriteString(l[:m[1]])
		l = v
		if !secret {
			continue
		}
		if v == "" {
			switch {
			case sep != ":":
				return b.String(), n, nextNone // an empty setting
			case strict:
				return b.String(), n, nextValue
			}
			return b.String(), n, nextMaybe
		}
		if sep == "=" && v[0] == '=' { // a comparison
			skip := len(v) - len(strings.TrimLeft(v, "= "))
			b.WriteString(v[:skip])
			v, l, sep = v[skip:], v[skip:], ":"
		}
		if t := goTypeRe.FindString(v); t != "" {
			b.WriteString(t)
			v = v[len(t):]
			l = v
		}
		switch {
		case v == "",
			sep == ":" && gap == "" && strings.HasPrefix(v, "//"),
			lower == "auth" && sep == ":" && !quoted,
			lower == "pwd" && v[0] == '/', // the working directory
			// volume "db-secret" : secret "db-secret" not found
			quoted && !strict && space != "" && sep == ":" && !strings.ContainsAny(v[:1], `"'[{`),
			strings.HasSuffix(lower, "tokens") && strings.TrimLeft(firstWord(v), "0123456789.,;)}") == "": // how many
			continue
		case innerKeyRe.MatchString(v):
			if i := strings.IndexByte(v[:min(len(v), 4096)], '}'); i >= 0 {
				inner = len(v) - i
			}
			continue
		case first && sep == ":" && blockRe.MatchString(v):
			b.WriteString(v)
			return b.String(), n, nextBlock
		}
		c := span{strict: strict || sep != ":", set: sep != ":", list: true, quotedKey: quoted, first: first && strict && sep == "=", line: first && sep == ":" && gap != ""}
		if strings.HasSuffix(lower, "authorization") || strings.HasSuffix(lower, "cookie") {
			c.header = true
			if len(pre) > 0 && strings.IndexByte(`"'`, pre[len(pre)-1]) >= 0 {
				c.until = pre[len(pre)-1]
			}
		}
		if !c.strict && quotedStart(v) < 0 && proseWords[strings.ToLower(strings.Trim(firstWord(v), `.,:;()[]{}"'\`))] {
			// An error: only what looks like a token in its first words is hidden.
			for i := 0; i < 6 && l != ""; i++ {
				w := firstWord(l)
				if strings.ContainsAny(strings.TrimRight(w, ":"), "=:") && !looksRandomPart(w) {
					break
				}
				if looksRandom(w) {
					b.WriteString(redactedMark)
					n++
				} else {
					b.WriteString(w)
				}
				l = l[len(w):]
				trimmed := strings.TrimLeft(l, " \t")
				b.WriteString(l[:len(l)-len(trimmed)])
				l = trimmed
			}
			continue
		}
		start, end := secretSpan(v, c)
		if end > start {
			b.WriteString(v[:start] + redactedMark)
			n++
		} else {
			b.WriteString(v[:end])
		}
		l = v[end:]
	}
}

// looksRandomPart reports a token with a : in it, but no name before it.
func looksRandomPart(w string) bool { return !strings.Contains(w, "=") && looksRandom(w) }

// lastPart is the end of a text: enough for the words before a name.
func lastPart(s string) string { return s[max(len(s)-40, 0):] }

func firstWord(s string) string {
	if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
		return s[:i]
	}
	return s
}

// span is how far the value of a secret goes.
type span struct {
	strict    bool // a password, or after a =: a word of an error is a value too
	set       bool // after a =: whatever is there is the value
	quotedKey bool // JSON: it ends at a comma
	list      bool
	first     bool // password=… at the start of a line: up to the next name
	line      bool // YAML: up to the end of the line
	header    bool // of HTTP: it has spaces and commas
	until     byte // the quote around the header
}

// secretSpan finds the secret a value starts with. An empty span at end is
// for what is not one, to be skipped.
func secretSpan(v string, c span) (start, end int) {
	if h := hiddenRe.FindString(v); h != "" {
		return len(h), len(h)
	}
	if notValueRe.MatchString(v) || !c.set && nothingRe.MatchString(v) {
		return 0, 0
	}
	if start, end = quotedValue(v); end >= 0 {
		if h := hiddenRe.MatchString(v[start:]); h || notValueRe.MatchString(v[start:end]) {
			return end, end
		}
		return start, end
	}
	end = len(firstWord(v))
	switch {
	case c.list && listRe.MatchString(v[:min(len(v), 4096)]):
		return 0, strings.IndexByte(v, ']') + 1
	case c.header:
		if i := strings.IndexByte(v, c.until); c.until != 0 && i >= 0 {
			return 0, i
		}
		return 0, len(v)
	case c.line:
		return 0, len(v)
	case c.first:
		if ix := nextWordRe.FindStringIndex(v); ix != nil {
			return 0, ix[0]
		}
		return 0, len(v)
	case c.quotedKey:
		if i := strings.IndexAny(v[:end], ",}]"); i > 0 {
			end = i
		}
	default:
		if ix := nextPairRe.FindStringIndex(v[:end]); ix != nil && ix[0] > 0 {
			end = ix[0]
		}
	}
	if t := strings.TrimRight(v[:end], `)]}>,;"'\`); t != "" {
		end = len(t)
	}
	return 0, end
}

func quotedStart(v string) int { _, end := quotedValue(v); return end }

// quotedValue finds the value in quotes v starts with, also in JSON quoted
// once more (\"…\"). end is -1 when there are none; without the closing ones
// it is the end of the line.
func quotedValue(v string) (start, end int) {
	i := 0
	if len(v) > 1 && strings.IndexByte("bru", v[0]) >= 0 && (v[1] == '"' || v[1] == '\'') {
		i = 1 // b'…' of Python
	}
	level := 0
	for i < len(v) && v[i] == '\\' {
		i, level = i+1, level+1
	}
	if i >= len(v) || v[i] != '"' && v[i] != '\'' {
		return 0, -1
	}
	q := v[i]
	start = i + 1
	slashes := 0
	for j := start; j < len(v); j++ {
		switch {
		case v[j] == '\\':
			slashes++
			continue
		case v[j] == q && slashes%(2*(level+1)) == level:
			return start, j - level
		}
		slashes = 0
	}
	return start, len(v)
}
