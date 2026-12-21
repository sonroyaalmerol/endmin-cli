package scan

import (
	"slices"
	"strings"
	"testing"
)

// fake joins the parts of a made-up key, so that this file does not itself
// look like it holds one.
func fake(parts ...string) string { return strings.Join(parts, "") }

func values(source, text string) []string {
	var out []string
	for _, f := range Scan(source, text) {
		if text[f.Start:f.End] != f.Value {
			panic("finding does not match its span")
		}
		out = append(out, f.Value)
	}
	return out
}

func TestSecretsAreFound(t *testing.T) {
	github := fake("ghp", "_", "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45")
	slack := fake("xoxb", "-", "263594206564", "-", "2343594206574", "-", "FGqddMF8t08v8N7Oq4i57vs1")
	pem := fake("-----BEGIN RSA ", "PRIVATE KEY-----\n", strings.Repeat("MIIEpAIBAAKCAQEA7bq1xZ0c\n", 6), "-----END RSA ", "PRIVATE KEY-----")
	for _, tc := range []struct{ name, source, text, want string }{
		{"known format in prose", "", "use " + github + " to log in", github},
		{"a bundled provider rule", "", "SLACK=" + slack + "\n", slack},
		{"env file", "read_file .env", "PORT=80\nDB_PASSWORD=tr0ub4dor\n", "tr0ub4dor"},
		{"env file with line numbers", "read_file .env", "12\tDB_PASSWORD=tr0ub4dor\n", "tr0ub4dor"},
		{"lower case password in yaml", "cat values.yaml", "db:\n  password: sunflower\n", "sunflower"},
		{"json inside json", "", `{"log":"{\"api_key\":\"k3y-9fA2bC7d\"}"}`, "k3y-9fA2bC7d"},
		{"xml, as in OPNsense", "", "<user><password>hunter22x</password></user>", "hunter22x"},
		{"url", "", "postgres://app:pg-pass-1@db:5432/app", "pg-pass-1"},
		{"inside a log line", "", "GET /cb?access_token=a1B2c3D4e5&x=1 200", "a1B2c3D4e5"},
		{"inside an error", "", "open password=tr0ub4dor: no such file", "tr0ub4dor"},
		{"typed by a person", "your message", "the root password is opn-sense1, go ahead", "opn-sense1"},
		{"header", "", "Authorization: Basic YWRtaW46aHVudGVyMg==", "YWRtaW46aHVudGVyMg=="},
		{"a header in lower case with digits", "", "Authorization: Bearer abc-123-def", "abc-123-def"},
		{"a header of random letters", "", "Authorization: Bearer kqzvbnmtrwplxhgfdsaq", "kqzvbnmtrwplxhgfdsaq"},
		{"a password with a slash", "cat values.yaml", "password: moon/light\n", "moon/light"},
		{"command line", "", "mysql --password=s3cr3t-x -h db", "s3cr3t-x"},
		{"curl", "", "curl -s -u admin:opn-sense1 https://fw/api", "admin:opn-sense1"},
		{"shadow", "", "root:$6$rounds=5000$saltsalt$" + strings.Repeat("aB3.", 21) + ":19000::", "$6$rounds=5000$saltsalt$" + strings.Repeat("aB3.", 21)},
		{"code literal", "read_file auth.go", `const apiKey = "q8Zr1Lx0Vt5Nw3Kb7Yc2"`, "q8Zr1Lx0Vt5Nw3Kb7Yc2"},
		{"private key", "", "key:\n" + pem + "\n", pem},
		{"far into a long line", "", strings.Repeat("x ", 5000) + github, github},
	} {
		if got := values(tc.source, tc.text); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: found %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOrdinaryTextIsLeftAlone(t *testing.T) {
	for _, tc := range []struct{ source, text string }{
		{"read_file a.go", `password := os.Getenv("DB_PASSWORD")`},
		{"read_file a.go", "Token string `json:\"token\"`\nsecret = cfg.Secret\n"},
		{"read_file a.ts", "token: string;\nconst password = form.password"},
		{"read_file compose.yml", "POSTGRES_PASSWORD: ${DB_PASSWORD}\nsecretName: app-tls\npassword_file: /run/secrets/db\n"},
		{"read_file .env.example", "API_KEY=your-api-key-here\nSECRET=changeme\n"},
		{"", "max_tokens: 4096\nprompt_tokens=12345\ntokenizer: cl100k_base\n"},
		{"", "commit 9ee27131f0c2b1e6a7d4c5b8a9f0e1d2c3b4a5f6"},
		{"read_file web/locales/nl/common.json", `"setPassword": "Wachtwoord instellen1"`},
		{"", "export TOKEN={{secret:api}}\n"},
		{"", "password: {{secret:db_password_2}} and {{secret:ssh_password_web_1}}"},
		{"", "Enter your password: \nPassword required\n"},
		{"", "https://example.com/a:b/c@d"},
		{"", "       curl --anyauth --user me:secret1x https://example.com\n       curl -u 'k3yuser:Pa55w0rd!' https://api.example.org/v1\n"},
		{"read_file internal/storage/storage.go", "\tsecretKeyVar = \"S3_SECRET_ACCESS_KEY\"\n\tBackupSecretKey = \"RCLONE_CONFIG_S3_SECRET_ACCESS_KEY\"\n"},
		{"", "aws_secret_access_key: AWS_SECRET_ACCESS_KEY_V2\n"},
		{"", "rclone config create pbs s3 --secret S3_SECRET_ACCESS_KEY --token=RCLONE_CONFIG_PBS_TOKEN\n"},
		{"", "TS_SSH_ARGS+=(--auth-key=\"file:$TS_SSH_AUTH_KEY\")\nlines like `--auth-key=\"user:$VAR\"` in tool output"},
		{"", "source-secret: staging/\nSOURCE_SECRET=staging/shop/\n"},
		{"", "app login --token <token>\napp login --token \\u003ctoken\\u003e\n"},
		{"", "app sync --secret staging/ --all\n"},
		{"read_file api_test.go", "map[string]string{\"Authorization\": \"Bearer sgl_env_only\"}\n"},
		{"read_file main_test.go", "testToken = \"sgl_cli_token_1234567890\"\notherToken = \"sgl_config_token_000000\"\nToken: \"0123456789abcdef01234567\"\n"},
		{"read_file auth_test.go", "req.Header.Set(\"X\", \"y\")\n// Authorization: Bearer test-token\n"},
	} {
		if got := values(tc.source, tc.text); len(got) > 0 {
			t.Errorf("%q in %q: found %q", tc.text, tc.source, got)
		}
	}
}

// TestBundledRules compiles every provider rule, which otherwise happens only
// when its service first turns up.
func TestBundledRules(t *testing.T) {
	p := loadProviders()
	if len(p.rules) < 400 {
		t.Fatalf("%d provider rules", len(p.rules))
	}
	for i := range p.rules {
		r := &p.rules[i]
		if r.Group > r.pattern().NumSubexp() || len(r.Keywords) == 0 || Identifier(r.name()) != r.name() {
			t.Errorf("rule %s is unusable", r.ID)
		}
	}
}

func TestCleanTextCostsNoAllocation(t *testing.T) {
	text := strings.Repeat("plain output line 42 with nothing of note in it at all\n", 200)
	Scan("", text) // loads the rules
	if n := testing.AllocsPerRun(50, func() { Scan("", text) }); n > 0 {
		t.Fatalf("%v allocations for text without a secret", n)
	}
}

func TestSharedKeywordsKeepFormatPriority(t *testing.T) {
	token := fake("ghp", "_", "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45")
	text := "key = ignored\nPaSsWoRd=\"" + token + "\"\n\nAPI_KEY=\"mix7Vx3pL9ab\""
	got := Scan("config.env", text)
	if len(got) != 2 || got[0].Value != token || got[0].Kind != "GitHub token" || got[1].Value != "mix7Vx3pL9ab" {
		t.Fatalf("unexpected findings %v", got)
	}
}
