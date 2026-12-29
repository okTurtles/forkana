// Copyright 2022 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// This is primarily coped from /tests/integration/integration_test.go
//   TODO: Move common functions to shared file

//nolint:forbidigo // use of print functions is allowed in tests
package e2e

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"code.gitea.io/gitea/cmd"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/graceful"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/testlogger"
	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/modules/web"
	"code.gitea.io/gitea/routers"
	moderation_service "code.gitea.io/gitea/services/moderation"
	"code.gitea.io/gitea/tests"
)

var testE2eWebRoutes *web.Router

// moderationSpecs are the spec files that need moderation, which is off by default
// ([moderation] ENABLED): their Gitea runs with it on and its cases repository set up.
var moderationSpecs = map[string]bool{
	"article-report.test.e2e":     true,
	"moderation-queue.test.e2e":   true, // #542
	"moderation-case.test.e2e":    true, // #543
	"moderation-sources.test.e2e": true, // #545
}

func TestMain(m *testing.M) {
	// The delegate hooks of the test repositories call setting.AppPath, which is this test
	// executable, so the "hook" sub-commands have to be served before the test runner starts.
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		_ = cmd.RunMainApp(cmd.NewMainApp(cmd.AppVersion{}), os.Args...)
		log.GetManager().Close()
		os.Exit(0)
	}

	defer log.GetManager().Close()

	managerCtx, cancel := context.WithCancel(context.Background())
	graceful.InitManager(managerCtx)
	defer cancel()

	tests.InitTest(false)
	testE2eWebRoutes = routers.NormalRoutes()

	err := unittest.InitFixtures(
		unittest.FixturesOptions{
			Dir: filepath.Join(filepath.Dir(setting.AppPath), "models/fixtures/"),
		},
	)
	if err != nil {
		fmt.Printf("Error initializing test database: %v\n", err)
		os.Exit(1)
	}

	exitVal := m.Run()

	testlogger.WriterCloser.Reset()

	if err = util.RemoveAll(setting.Indexer.IssuePath); err != nil {
		fmt.Printf("util.RemoveAll: %v\n", err)
		os.Exit(1)
	}
	if err = util.RemoveAll(setting.Indexer.RepoPath); err != nil {
		fmt.Printf("Unable to remove repo indexer: %v\n", err)
		os.Exit(1)
	}

	os.Exit(exitVal)
}

// TestE2e should be the only test e2e necessary. It will collect all "*.test.e2e.ts" files in this directory and build a test for each.
func TestE2e(t *testing.T) {
	// Find the paths of all e2e test files in test directory.
	searchGlob := filepath.Join(filepath.Dir(setting.AppPath), "tests", "e2e", "*.test.e2e.ts")
	paths, err := filepath.Glob(searchGlob)
	if err != nil {
		t.Fatal(err)
	} else if len(paths) == 0 {
		t.Fatal(fmt.Errorf("No e2e tests found in %s", searchGlob))
	}
	paths = e2eShard(t, paths)

	runArgs := []string{"npx", "playwright", "test"}

	// To update snapshot outputs
	if _, set := os.LookupEnv("ACCEPT_VISUAL"); set {
		runArgs = append(runArgs, "--update-snapshots")
	}

	// Create new test for each input file
	for _, path := range paths {
		_, filename := filepath.Split(path)
		testname := filename[:len(filename)-len(filepath.Ext(path))]

		t.Run(testname, func(t *testing.T) {
			// The queue spec (#542) reaches the personal limit with few cases.
			if testname == "moderation-queue.test.e2e" {
				defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 3)()
			}
			// Default 2 minute timeout
			onGiteaRun(t, func(t *testing.T, _ *url.URL) {
				if moderationSpecs[testname] {
					defer test.MockVariableValue(&setting.Moderation.Enabled, true)()
					admin, err := user_model.GetUserByName(t.Context(), "user1")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin}); err != nil {
						t.Fatal(err)
					}
				}
				// Each subtest gets its own Gitea, so it runs its own spec file only: without the
				// path, every subtest would run the whole suite again.
				cmd := exec.Command(runArgs[0], slices.Concat(runArgs[1:], []string{path})...)
				cmd.Env = os.Environ()
				cmd.Env = append(cmd.Env, "GITEA_URL="+setting.AppURL)

				var stdout, stderr bytes.Buffer
				cmd.Stdout = &stdout
				cmd.Stderr = &stderr

				err = cmd.Run()
				if err != nil {
					// Currently colored output is conflicting. Using Printf until that is resolved.
					fmt.Printf("%v", stdout.String())
					fmt.Printf("%v", stderr.String())
					log.Fatal("Playwright Failed: %s", err)
				}

				fmt.Printf("%v", stdout.String())
			})
		})
	}
}

// e2eShard returns the spec files of this CI shard when TEST_SHARD and TEST_TOTAL_SHARDS
// are set (see the test-e2e matrix in .github/workflows/pull-e2e-tests.yml), or all of them.
// The files are dealt round-robin in sorted order. Sharding happens here rather than with
// Playwright's --shard because each spec file runs against its own Gitea in a subtest.
// A run narrowed with -test.run (make test-e2e-sqlite#name) is not sharded, so a requested
// spec on another shard is not silently skipped.
func e2eShard(t *testing.T, paths []string) []string {
	shardEnv, totalEnv := os.Getenv("TEST_SHARD"), os.Getenv("TEST_TOTAL_SHARDS")
	if shardEnv == "" || flag.Lookup("test.run").Value.String() != "" {
		return paths
	}
	total, err := strconv.Atoi(totalEnv)
	if err != nil || total < 1 {
		t.Fatalf("TEST_TOTAL_SHARDS must be a positive integer, got: %q", totalEnv)
	}
	shard, err := strconv.Atoi(shardEnv)
	if err != nil || shard < 1 || shard > total {
		t.Fatalf("TEST_SHARD must be in [1, %d], got: %q", total, shardEnv)
	}

	sorted := slices.Sorted(slices.Values(paths))
	var shardPaths []string
	for i, path := range sorted {
		if i%total == shard-1 {
			shardPaths = append(shardPaths, path)
		}
	}
	if len(shardPaths) == 0 {
		t.Fatalf("shard %d/%d has no e2e tests assigned", shard, total)
	}
	fmt.Printf("Running e2e shard %d/%d (%d of %d spec files)\n", shard, total, len(shardPaths), len(sorted))
	return shardPaths
}
