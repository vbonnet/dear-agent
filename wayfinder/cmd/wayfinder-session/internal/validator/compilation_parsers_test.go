package validator

import "testing"

// parserCase is one captured-style runner log and the counts BUILD must read
// from it. The samples follow the runners' real output, including the lines a
// naive parser trips on: cargo's trailing Doc-tests suite, Maven's [INFO]
// prefix and per-class lines, and test code that logs words like FAILOVER.
type parserCase struct {
	name         string
	output       string
	wantTests    int
	wantFailures int
}

func runParserCases(t *testing.T, lang string, cases []parserCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTests, gotFailures := parseTestOutput(tc.output, lang)
			if gotTests != tc.wantTests || gotFailures != tc.wantFailures {
				t.Errorf("parseTestOutput(%s) = tests %d, failures %d; want tests %d, failures %d",
					lang, gotTests, gotFailures, tc.wantTests, tc.wantFailures)
			}
		})
	}
}

func TestParseRustTestOutput_CountsEverySuite(t *testing.T) {
	runParserCases(t, "rust", []parserCase{
		{
			name: "library crate ends with an empty Doc-tests suite",
			output: `   Compiling demo v0.1.0 (/work/demo)
    Finished ` + "`test`" + ` profile [unoptimized + debuginfo] target(s) in 0.41s
     Running unittests src/lib.rs (target/debug/deps/demo-1a2b3c4d5e6f7a8b)

running 3 tests
test tests::adds ... ok
test tests::multiplies ... ok
test tests::subtracts ... ok

test result: ok. 3 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

   Doc-tests demo

running 0 tests

test result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s
`,
			wantTests: 3,
		},
		{
			name: "unit, integration and doc suites are summed",
			output: `     Running unittests src/lib.rs (target/debug/deps/demo-1a2b3c4d5e6f7a8b)

running 2 tests
test tests::adds ... ok
test tests::subtracts ... ok

test result: ok. 2 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

     Running tests/api.rs (target/debug/deps/api-9f8e7d6c5b4a3921)

running 4 tests
test creates_user ... ok
test deletes_user ... ok
test lists_users ... ok
test slow_import ... ignored

test result: ok. 3 passed; 0 failed; 1 ignored; 0 measured; 0 filtered out; finished in 0.02s

   Doc-tests demo

running 1 test
test src/lib.rs - add (line 3) ... ok

test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.15s
`,
			wantTests: 6,
		},
		{
			name: "a failed suite followed by a passing one keeps its failures",
			output: `     Running unittests src/lib.rs (target/debug/deps/demo-1a2b3c4d5e6f7a8b)

running 3 tests
test tests::adds ... ok
test tests::multiplies ... ok
test tests::subtracts ... FAILED

failures:

---- tests::subtracts stdout ----

thread 'tests::subtracts' panicked at src/lib.rs:20:9:
assertion ` + "`left == right`" + ` failed
  left: 1
 right: 2
note: run with ` + "`RUST_BACKTRACE=1`" + ` environment variable to display a backtrace


failures:
    tests::subtracts

test result: FAILED. 2 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s

     Running tests/api.rs (target/debug/deps/api-9f8e7d6c5b4a3921)

running 2 tests
test creates_user ... ok
test lists_users ... ok

test result: ok. 2 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.01s

error: 1 target failed:
    ` + "`-p demo --lib`" + `
`,
			wantTests:    5,
			wantFailures: 1,
		},
		{
			name: "coloured result lines, as with CARGO_TERM_COLOR=always",
			output: "test result: \x1b[31mFAILED\x1b[0m. 2 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n" +
				"test result: \x1b[32mok\x1b(B\x1b[m. 3 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n",
			wantTests:    6,
			wantFailures: 1,
		},
	})
}

func TestParseJavaTestOutput_MavenSummary(t *testing.T) {
	runParserCases(t, "java", []parserCase{
		{
			name: "surefire 3 passing run counts the Results total once",
			output: `[INFO] -------------------------------------------------------
[INFO]  T E S T S
[INFO] -------------------------------------------------------
[INFO] Running com.example.AppTest
[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.045 s -- in com.example.AppTest
[INFO] Running com.example.UtilTest
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.012 s -- in com.example.UtilTest
[INFO]
[INFO] Results:
[INFO]
[INFO] Tests run: 5, Failures: 0, Errors: 0, Skipped: 0
[INFO]
[INFO] ------------------------------------------------------------------------
[INFO] BUILD SUCCESS
[INFO] ------------------------------------------------------------------------
`,
			wantTests: 5,
		},
		{
			name: "failures and errors both count, skipped tests do not",
			output: `[INFO] Running com.example.AppTest
[ERROR] Tests run: 4, Failures: 1, Errors: 1, Skipped: 1, Time elapsed: 0.05 s <<< FAILURE! -- in com.example.AppTest
[ERROR] com.example.AppTest.testAdd -- Time elapsed: 0.01 s <<< FAILURE!
org.opentest4j.AssertionFailedError: expected: <3> but was: <4>
[ERROR] com.example.AppTest.testLoad -- Time elapsed: 0.01 s <<< ERROR!
java.io.FileNotFoundException: fixture.json
[INFO] Running com.example.UtilTest
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.012 s -- in com.example.UtilTest
[INFO]
[INFO] Results:
[INFO]
[ERROR] Failures:
[ERROR]   AppTest.testAdd:15 expected: <3> but was: <4>
[ERROR] Errors:
[ERROR]   AppTest.testLoad:22 » FileNotFound fixture.json
[INFO]
[ERROR] Tests run: 6, Failures: 1, Errors: 1, Skipped: 1
[INFO]
[INFO] ------------------------------------------------------------------------
[INFO] BUILD FAILURE
`,
			wantTests:    5,
			wantFailures: 2,
		},
		{
			name: "multi-module reactor sums each module's total",
			output: `[INFO] Building core 1.0 [1/2]
[INFO] Running com.example.core.CoreTest
[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.02 s -- in com.example.core.CoreTest
[INFO]
[INFO] Results:
[INFO]
[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0
[INFO]
[INFO] Building api 1.0 [2/2]
[INFO] Running com.example.api.ApiTest
[INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.03 s -- in com.example.api.ApiTest
[INFO]
[INFO] Results:
[INFO]
[INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0
[INFO]
[INFO] Reactor Summary for parent 1.0:
[INFO] BUILD SUCCESS
`,
			wantTests: 7,
		},
		{
			name: "surefire 2 log without level prefixes",
			output: `-------------------------------------------------------
 T E S T S
-------------------------------------------------------
Running com.example.AppTest
Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.045 sec

Results :

Tests run: 3, Failures: 0, Errors: 0, Skipped: 0

[INFO] BUILD SUCCESS
`,
			wantTests: 3,
		},
		{
			name: "per-class lines alone still count when no total was printed",
			output: `[INFO] Running com.example.AppTest
[INFO] Tests run: 3, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.045 s -- in com.example.AppTest
[INFO] Running com.example.UtilTest
[ERROR] Tests run: 2, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.012 s <<< FAILURE! -- in com.example.UtilTest
`,
			wantTests:    5,
			wantFailures: 1,
		},
		{
			name: "a module that crashed before its total keeps its failures",
			output: `[INFO] Building core 1.0                                                 [1/2]
[INFO] Running com.example.core.CoreTest
[ERROR] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.02 s <<< FAILURE! -- in com.example.core.CoreTest
[ERROR] The forked VM terminated without properly saying goodbye. VM crash or System.exit called?
[INFO]
[INFO] Building api 1.0                                                  [2/2]
[INFO] Running com.example.api.ApiTest
[INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.03 s -- in com.example.api.ApiTest
[INFO]
[INFO] Results:
[INFO]
[INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0
[INFO]
[INFO] BUILD FAILURE
`,
			wantTests:    7,
			wantFailures: 1,
		},
		{
			name: "a class skipped as a whole does not subtract from the count",
			output: `[INFO] Tests run: 0, Failures: 0, Errors: 0, Skipped: 1, Time elapsed: 0 s -- in com.example.SlowTest
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.01 s -- in com.example.AppTest
`,
			wantTests: 2,
		},
		{
			name: "a module total of only skipped tests does not subtract from other modules",
			output: `[INFO] Building core 1.0 [1/2]
[WARNING] Tests run: 0, Failures: 0, Errors: 0, Skipped: 1
[INFO] Building api 1.0 [2/2]
[INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0
`,
			wantTests: 4,
		},
		{
			name: "a lone total of only skipped tests counts none",
			output: `[WARNING] Tests run: 0, Failures: 0, Errors: 0, Skipped: 1
`,
		},
		{
			name: "JUnit's own two-field totals, one per run",
			output: `There was 1 failure:
1) rejects(com.example.AppTest)

FAILURES!!!
Tests run: 3,  Failures: 1

Tests run: 2, Failures: 0
`,
			wantTests:    5,
			wantFailures: 1,
		},
		{
			name: "a two-field total covers the class lines before it",
			output: `[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.02 s -- in com.example.AppTest
[ERROR] Tests run: 4, Failures: 1
`,
			wantTests:    4,
			wantFailures: 1,
		},
		{
			name: "a two-field total printed by a test is not the module's",
			output: `[INFO] Running com.example.RunnerTest
Tests run: 1,  Failures: 1
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.02 s -- in com.example.RunnerTest
Tests run: 1,  Failures: 1
[INFO] Results:
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0
`,
			wantTests: 2,
		},
		{
			name: "two-field totals printed by tests do not hide a crashed module's class lines",
			output: `Tests run: 5,  Failures: 2
[ERROR] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.02 s <<< FAILURE! -- in com.example.RunnerTest
Tests run: 1,  Failures: 0
[ERROR] The forked VM terminated without properly saying goodbye. VM crash or System.exit called?
`,
			wantTests:    3,
			wantFailures: 1,
		},
		{
			name: "counts quoted inside a test's log line are not a summary",
			output: `Example output: Tests run: 3, Failures: 0
Expected "Tests run: 3, Failures: 0, Errors: 0" in stdout
Tests run: 3, Failures: 0 was the expected text
`,
		},
		{
			name: "an application's own log line does not end a module",
			output: `[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.02 s -- in com.example.IndexTest
Building index [1/3]
replayed: [INFO] Building index [2/3]
[INFO] Results:
[INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0
`,
			wantTests: 2,
		},
		{
			name: "a timestamped module header still ends a crashed module",
			output: `10:15:30.123 [INFO] Building core 1.0 [1/2]
10:15:31.123 [ERROR] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0, Time elapsed: 0.02 s <<< FAILURE! -- in com.example.CoreTest
10:15:32.123 [INFO] Building api 1.0 [2/2]
10:15:33.123 [INFO] Tests run: 4, Failures: 0, Errors: 0, Skipped: 0
`,
			wantTests:    7,
			wantFailures: 1,
		},
		{
			name: "timestamped Maven lines, and a total that reports flaky tests",
			output: `2026-12-27 10:15:30,123 [INFO] Tests run: 2, Failures: 0, Errors: 0, Skipped: 0, Time elapsed: 0.1 s -- in com.example.AppTest
2026-12-27 10:15:31,456 [ERROR] Tests run: 3, Failures: 1, Errors: 0, Skipped: 0, Flakes: 1
`,
			wantTests:    3,
			wantFailures: 1,
		},
	})
}

func TestParseJSTestOutput_RunnerStatusLines(t *testing.T) {
	runParserCases(t, "javascript", []parserCase{
		{
			name: "jest passing run whose tests log FAILOVER and AUTH_FAILED",
			output: `
> demo@1.0.0 test
> jest

  console.log
    FAILOVER to replica db-2

      at Object.log (src/db.test.js:5:13)

  console.warn
    login rejected: AUTH_FAILED

      at Object.warn (src/auth.test.js:12:15)

PASS src/db.test.js
PASS src/auth.test.js

Test Suites: 2 passed, 2 total
Tests:       5 passed, 5 total
Snapshots:   0 total
Time:        0.812 s
Ran all test suites.
`,
			wantTests: 5,
		},
		{
			name: "jest verbose run with a failure and a skip",
			output: `PASS src/auth.test.js
  auth
    ✓ logs in (3 ms)
    ✓ rejects a bad password (1 ms)
FAIL src/payments.test.js
  payments
    ✕ charges the card (4 ms)
    ○ skipped refunds the card

  ● payments › charges the card

    expect(received).toBe(expected) // Object.is equality

    Expected: "PAID"
    Received: "FAILED"

Test Suites: 1 failed, 1 passed, 2 total
Tests:       1 failed, 1 skipped, 2 passed, 4 total
Snapshots:   0 total
Time:        0.61 s
`,
			wantTests:    3,
			wantFailures: 1,
		},
		{
			name: "vitest summary",
			output: `
 ✓ src/db.test.ts (2 tests) 3ms
 ❯ src/auth.test.ts (2 tests | 1 failed) 5ms
   × rejects a bad password 3ms
     → expected 'AUTH_FAILED' to be 'DENIED'

 Test Files  1 failed | 1 passed (2)
      Tests  1 failed | 3 passed (4)
   Start at  10:15:02
   Duration  412ms
`,
			wantTests:    4,
			wantFailures: 1,
		},
		{
			name: "mocha spec reporter",
			output: `

  auth
    ✔ logs in
FAILOVER to replica db-2
    ✔ fails over to the replica
    1) rejects a bad password


  2 passing (8ms)
  1 failing

  1) auth
       rejects a bad password:
     AssertionError: expected 'AUTH_FAILED' to equal 'DENIED'
`,
			wantTests:    3,
			wantFailures: 1,
		},
		{
			name: "node test runner spec reporter",
			output: `✔ logs in (0.8ms)
FAILOVER to replica db-2
✔ fails over to the replica (0.3ms)
ℹ tests 2
ℹ suites 0
ℹ pass 2
ℹ fail 0
ℹ cancelled 0
ℹ skipped 0
ℹ todo 0
ℹ duration_ms 41.2
`,
			wantTests: 2,
		},
		{
			name:      "jest summary with forced colour",
			output:    "PASS src/db.test.js\n\x1b[1mTests:\x1b[22m       \x1b[1m\x1b[32m5 passed\x1b[39m\x1b[22m, 5 total\n",
			wantTests: 5,
		},
		{
			name:         "node test runner TAP output with CRLF line ends",
			output:       "TAP version 13\r\nok 1 - logs in\r\nnot ok 2 - fails over\r\n1..2\r\n# tests 2\r\n# pass 1\r\n# fail 1\r\n",
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "status marks alone are counted when no summary was printed",
			output: `  ✓ logs in
  ✗ charges the card
  AUTH_FAILED logged by the client
`,
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "turborepo prefixes every line and each package has a summary",
			output: `web:test: PASS src/a.test.js
web:test: Tests:       5 passed, 5 total
api:test: FAIL src/b.test.js
api:test: Tests:       1 failed, 2 passed, 3 total
`,
			wantTests:    8,
			wantFailures: 1,
		},
		{
			name: "pnpm -r prefixes every line, with a different runner per package",
			output: `packages/web test: AUTH_FAILED logged by the client
packages/web test:       Tests  3 passed (3)
packages/api test:   2 passing (8ms)
packages/api test:   1 failing
packages/cli test: ℹ pass 4
packages/cli test: ℹ fail 0
`,
			wantTests:    10,
			wantFailures: 1,
		},
		{
			name: "a package without a summary keeps its marks beside one that finished",
			output: `api:test: ✖ failed to load
web:test: ✓ ok
web:test: Tests:       2 passed, 2 total
api:test: ✔ ok
`,
			wantTests:    4,
			wantFailures: 1,
		},
		{
			name: "npm workspaces, where the first package crashed before its summary",
			output: `
> api@1.0.0 test
> mocha

  ✔ logs in
  ✖ charges the card

> web@1.0.0 test
> jest

  ✓ renders (2 ms)
  ✓ submits (1 ms)
Tests:       2 passed, 2 total
`,
			wantTests:    4,
			wantFailures: 1,
		},
		{
			name: "node test runner counts a cancelled test as a failure",
			output: `✔ logs in (0.8ms)
✖ waits for the queue (30001.2ms)
ℹ tests 2
ℹ pass 1
ℹ fail 0
ℹ cancelled 1
`,
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "jest suite that failed to load is a failure but not a test",
			output: `FAIL src/db.test.js
  ● Test suite failed to run

    Cannot find module './db' from 'src/db.test.js'

Test Suites: 1 failed, 1 total
Tests:       0 total
`,
			wantFailures: 1,
		},
		{
			name: "vitest file that failed to load beside one that passed",
			output: ` Test Files  1 failed | 1 passed (2)
      Tests  2 passed (2)
`,
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "vitest run in which no file loaded",
			output: ` Test Files  1 failed (1)
      Tests  no tests
`,
			wantFailures: 1,
		},
		{
			name: "log lines that only start like a summary do not replace the marks",
			output: `2 failing requests were retried
Tests 5 endpoints in total
Tests: 3 passed validation
Test Files 4 failed to upload
  ✓ retries
  ✗ gives up after three
`,
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "one script that runs jest twice keeps each run's failures",
			output: `Test Suites: 1 failed, 1 total
Tests:       0 total
Test Suites: 1 failed, 1 total
Tests:       2 failed, 2 total
`,
			wantTests:    2,
			wantFailures: 3,
		},
		{
			name: "a jest run cut off before its Tests line keeps its failed suite when jest runs again",
			output: `Test Suites: 1 failed, 1 total
Test Suites: 1 failed, 1 total
Tests:       2 failed, 2 total
`,
			wantTests:    2,
			wantFailures: 3,
		},
		{
			name: "a cut-off jest run keeps its failed suite beside a later run that passed",
			output: `Test Suites: 2 failed, 2 total
Test Suites: 1 passed, 1 total
Tests:       3 passed, 3 total
`,
			wantTests:    3,
			wantFailures: 2,
		},
		{
			name: "two jest runs that were both cut off keep both runs' failed suites",
			output: `Test Suites: 2 failed, 2 total
Test Suites: 1 failed, 1 total
`,
			wantFailures: 3,
		},
		{
			name: "a quoted log line with an email address does not start a new package",
			output: `> demo@1.0.0 test
> jest --verbose

  ✓ first (2 ms)
> ops@example.com retried
Tests:       1 passed, 1 total
`,
			wantTests: 1,
		},
		{
			name: "npm workspaces without a version, and with a scoped name and a prerelease",
			output: `> cli@2.0.0 test
> mocha

  ✓ parses

> api@ test
> mocha

  1 passing (4ms)

> @acme/web@1.0.0-rc.1 test
> mocha

  ✓ renders
`,
			wantTests: 3,
		},
		{
			name: "status marks from pretest and posttest scripts are not tests",
			output: `> demo@1.0.0 pretest
> eslint . && echo "✓ lint"

✓ lint

> demo@1.0.0 test
> jest --passWithNoTests

Tests:       0 total

> demo@1.0.0 posttest
> ./report.sh

✗ no coverage to upload
`,
		},
		{
			name: "status marks from a script that pretest runs are not tests",
			output: `> demo@1.0.0 pretest
> npm run lint

> demo@1.0.0 lint
> eslint . && echo "✓ lint complete"

✓ lint complete

> demo@1.0.0 test
> node --test

ℹ tests 0
ℹ suites 0
ℹ pass 0
ℹ fail 0
ℹ cancelled 0
`,
		},
		{
			name: "test scripts with a suffix keep their marks when they stop early",
			output: `> demo@1.0.0 test
> npm run test:unit; npm run test-e2e

> demo@1.0.0 test:unit
> mocha unit

  ✓ adds

> demo@1.0.0 test-e2e
> mocha e2e

  ✗ logs in
`,
			wantTests:    2,
			wantFailures: 1,
		},
		{
			name: "a summary counts whatever the script is called",
			output: `> demo@1.0.0 test
> npm run verify

> demo@1.0.0 verify
> vitest run

 Test Files  1 failed | 1 passed (2)
      Tests  1 failed | 2 passed | 1 expected fail | 1 skipped (5)
`,
			wantTests:    3,
			wantFailures: 1,
		},
		{
			name: "tests that a pretest script runs still count",
			output: `> demo@1.0.0 pretest
> mocha unit

  2 passing (4ms)
  1 failing

> demo@1.0.0 test
> mocha integration

  1 passing (9ms)
`,
			wantTests:    4,
			wantFailures: 1,
		},
	})
}
