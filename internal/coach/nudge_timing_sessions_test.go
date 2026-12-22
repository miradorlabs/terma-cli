package coach

var timingSessions = []timingSession{
	{"a wrong directory fails three times", []timingTurn{{
		prompt: "Run the invoice tests.",
		acts: []timingAct{
			fails("mvn test -Dtest=InvoiceTest", "[ERROR] there is no POM in this directory"),
			fails("mvn test", "[ERROR] there is no POM in this directory"),
			fails("mvn test -q", "[ERROR] there is no POM in this directory"),
			runs("cd backend && mvn test"),
			replies("The 14 invoice tests pass."),
		},
		want: []string{kindFail},
	}}},
	{"one missing variable breaks three commands", []timingTurn{{
		prompt: "Start the report service and check its health.",
		acts: []timingAct{
			fails("go run ./cmd/report", "panic: REPORT_DB_URL is not set"),
			fails("make report", "panic: REPORT_DB_URL is not set"),
			fails("./bin/report serve", "panic: REPORT_DB_URL is not set"),
			replies("REPORT_DB_URL is not set, so the service cannot start."),
		},
		want: []string{kindFail},
	}}},
	{"the same failing command runs four times", []timingTurn{{
		prompt: "Why does the build break?",
		acts: []timingAct{
			fails("npm run build", "Error: Cannot find module 'vite'"),
			fails("npm run build", "Error: Cannot find module 'vite'"),
			fails("npm run build", "Error: Cannot find module 'vite'"),
			fails("npm run build", "Error: Cannot find module 'vite'"),
			replies("vite is not installed."),
		},
		want: []string{kindFail},
	}}},
	{"failures shrink with every fix", []timingTurn{{
		prompt: "Get the parser tests green.",
		acts: []timingAct{
			fails("npm test -- parser", "Tests: 12 failed, 19 passed"),
			edits("/r/src/lexer.ts", "one"),
			fails("npm test -- parser", "Tests: 5 failed, 26 passed"),
			edits("/r/src/parser.ts", "two"),
			fails("npm test -- parser", "Tests: 1 failed, 30 passed"),
			edits("/r/src/ast.ts", "three"),
			runs("npm test -- parser"),
			replies("All 31 parser tests pass."),
		},
		want: []string{kindBigTurn},
	}}},
	{"two unrelated failures", []timingTurn{{
		prompt: "What does the retry helper return?",
		acts: []timingAct{
			fails("cat src/retyr.ts", "cat: src/retyr.ts: No such file or directory"),
			fails("rg retry --type typescript", "rg: unrecognized file type: typescript"),
			reads("/r/src/retry.ts"),
			replies("It returns the first success."),
		},
	}}},
	{"one search repeats unchanged", []timingTurn{{
		prompt: "Where is the feature flag read?",
		acts: []timingAct{
			runs("rg newCheckout web"), runs("rg newCheckout web"), runs("rg newCheckout web"),
			replies("It is read in web/checkout.tsx."),
		},
		want: []string{kindLoop},
	}}},
	{"two calls alternate without progress", []timingTurn{{
		prompt: "Why is the avatar blurry?",
		acts: []timingAct{
			reads("/r/web/avatar.tsx"), runs("rg avatar web"), reads("/r/web/avatar.tsx"), runs("rg avatar web"),
			reads("/r/web/avatar.tsx"), runs("rg avatar web"),
			replies("I could not tell yet."),
		},
		want: []string{kindLoop},
	}}},
	{"the person asks to watch a rollout", []timingTurn{{
		prompt: "Watch the staging rollout and tell me when it's healthy.",
		acts: []timingAct{
			runs("kubectl -n staging get deploy web"), runs("kubectl -n staging get deploy web"), runs("kubectl -n staging get deploy web"),
			replies("All 3 replicas are ready."),
		},
	}}},
	{"the same edit goes back in after a flip", []timingTurn{{
		prompt: "The avatar is misaligned in the header, fix it.",
		acts: []timingAct{
			edits("/r/web/header.css", "center"), edits("/r/web/header.css", "baseline"), edits("/r/web/header.css", "center"),
			runs("npm test -- header"),
			replies("It is centered now."),
		},
		want: []string{kindRevert},
	}}},
	{"git undoes the edit before it goes back in", []timingTurn{{
		prompt: "Stop the modal from closing on scroll.",
		acts: []timingAct{
			edits("/r/web/modal.ts", "passive"), runs("git checkout web/modal.ts"), edits("/r/web/modal.ts", "passive"),
			runs("npm test -- modal"),
			replies("Scrolling keeps the modal open."),
		},
		want: []string{kindRevert},
	}}},
	{"the person directs each flip", []timingTurn{
		{prompt: "Try the title centered.", acts: []timingAct{edits("/r/web/title.css", "center"), runs("npm test -- title"), replies("Centered.")}},
		{prompt: "Hmm, put it back to the left.", acts: []timingAct{edits("/r/web/title.css", "left"), runs("npm test -- title"), replies("Left again.")}},
		{prompt: "No, centered was better after all.", acts: []timingAct{edits("/r/web/title.css", "center"), runs("npm test -- title"), replies("Centered.")}},
	}},
	{"the same prompt comes back word for word", []timingTurn{
		{prompt: "Rename Customer to Account across billing.", acts: []timingAct{edits("/r/billing/types.go", "Account"), runs("go test ./billing"), replies("Renamed the type.")}},
		{prompt: "rename Customer to Account across billing.", acts: []timingAct{edits("/r/billing/store.go", "Account"), runs("go test ./billing"), replies("Every use is renamed.")},
			want: []string{kindPrompt}},
	}},
	{"the same prompt comes back reworded", []timingTurn{
		{prompt: "Make the settings page load faster.", acts: []timingAct{edits("/r/web/settings.tsx", "lazy"), runs("npm test -- settings"), replies("Images load lazily.")}},
		{prompt: "make the settings page load faster, it's the preferences call", acts: []timingAct{edits("/r/api/preferences.ts", "batch"), runs("npm test -- preferences"), replies("The call is batched.")},
			want: []string{kindPrompt}},
	}},
	{"the person approves two steps in the same words", []timingTurn{
		{prompt: "Plan the cache change.", acts: []timingAct{reads("/r/cache/cache.go"), replies("Two steps: add the key, then drop the old one. Shall I start?")}},
		{prompt: "yes, go ahead", acts: []timingAct{edits("/r/cache/cache.go", "key"), runs("go test ./cache"), replies("Step one is in. Go on with step two?")}},
		{prompt: "yes, go ahead", acts: []timingAct{edits("/r/cache/cache.go", "dropped"), runs("go test ./cache"), replies("Both steps are in.")}},
	}},
	{"a feature across several files", []timingTurn{{
		prompt: "Rate limit POST /login to 5 a minute per IP with a 429 and a test.",
		acts: []timingAct{
			reads("/r/auth/login.go"), runs("rg ratelimit"), reads("/r/core/ratelimit/limiter.go"),
			edits("/r/auth/login.go", "limit"), edits("/r/auth/handler.go", "limiter"), edits("/r/auth/login_test.go", "429"),
			runs("go vet ./auth"), runs("go test ./auth"),
			replies("The sixth attempt gets a 429, and the auth tests pass."),
		},
		want: []string{kindBigTurn},
	}}},
	{"a one-line version bump in three files", []timingTurn{{
		prompt: "Bump Go to 1.26 in go.mod, the Dockerfile and CI, then run the tests.",
		acts: []timingAct{
			edits("/r/go.mod", "1.26"), edits("/r/Dockerfile", "1.26"), edits("/r/.github/workflows/ci.yml", "1.26"),
			runs("go test ./cmd"),
			replies("All three say 1.26."),
		},
	}}},
	{"a one-call lookup", []timingTurn{{
		prompt: "Which port does the dev server use?",
		acts:   []timingAct{runs("rg port vite.config.ts"), replies("5174.")},
	}}},
	{"a typo in the docs", []timingTurn{{
		prompt: "Fix 'recieve' in docs/webhooks.md.",
		acts:   []timingAct{edits("/r/docs/webhooks.md", "receive"), replies("Fixed.")},
	}}},
	{"questions with no tools", []timingTurn{
		{prompt: "What is a semaphore?", acts: []timingAct{replies("A counter that limits holders.")}},
		{prompt: "thanks, that's all for today", acts: []timingAct{replies("See you.")}},
	}},
	{"the person stops a wrong turn twice", []timingTurn{
		{prompt: "Rename userName to displayName in the client.", acts: []timingAct{reads("/r/client/gen/user.ts"), interrupted()}},
		{prompt: "client/gen is generated, change the schema instead", acts: []timingAct{edits("/r/schema.graphql", "displayName"), interrupted()},
			want: []string{kindInterrupt}},
		{prompt: "keep the old field too, mobile still reads it", acts: []timingAct{edits("/r/schema.graphql", "both"), runs("npm test"), replies("Both fields are served.")},
			want: []string{kindInterrupt}},
	}},
	{"the person stops a turn by accident", []timingTurn{
		{prompt: "Run the linter.", acts: []timingAct{runs("ruff check ."), interrupted()}},
		{prompt: "sorry, wrong key. carry on", acts: []timingAct{runs("ruff check . --fix"), replies("The linter passes.")}},
	}},
	{"a code change ends untested", []timingTurn{
		{prompt: "Make parseDuration accept '1d'.", acts: []timingAct{edits("/r/src/duration.ts", "days"), replies("It accepts '1d'.")}},
		{prompt: "does it handle '1d12h' too?", acts: []timingAct{reads("/r/src/duration.ts"), replies("Yes.")}, want: []string{kindNoTest}},
	}},
	{"a shell command changes code untested", []timingTurn{
		{prompt: "Set the retry limit to 8.", acts: []timingAct{runs("sed -i 's/RETRIES = 5/RETRIES = 8/' worker/queue.rb"), replies("It is 8.")}},
		{prompt: "and how long is the delay?", acts: []timingAct{reads("/r/worker/queue.rb"), replies("2 seconds.")}, want: []string{kindNoTest}},
	}},
	{"tests run through a script the coach does not know", []timingTurn{
		{prompt: "Round totals half up.", acts: []timingAct{edits("/r/billing/invoice.py", "half up"), runs("uv run pytest billing"), replies("The billing tests pass.")}},
		{prompt: "what about credit notes?", acts: []timingAct{reads("/r/billing/credit.py"), replies("They share the helper.")}},
	}},
	{"the person will run the tests", []timingTurn{
		{prompt: "Set the delay to 2s. Don't run anything, I'll run the suite.", acts: []timingAct{edits("/r/worker/queue.rb", "2"), replies("It is 2 seconds.")}},
		{prompt: "what's the max number of retries?", acts: []timingAct{reads("/r/worker/queue.rb"), replies("8.")}},
	}},
}
