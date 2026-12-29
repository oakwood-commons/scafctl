---
title: "Getting Started"
weight: 1
bookCollapseSection: false
aliases:
  - "/docs/tutorials/"
---

# Getting Started

Follow this six-lesson onboarding track in order to install `scafctl`, understand resolvers and workflow actions, transform values with CEL and Go templates, and package solutions into OCI catalogs.

## Core Onboarding Track

1. [Getting Started](getting-started.md) -- Install `scafctl` and run your first solution (`STEP 01 OF 06`)
2. [Resolver Tutorial](resolver-tutorial.md) -- Master dynamic value resolution, fallbacks, and validation (`STEP 02 OF 06`)
3. [Actions Tutorial](actions-tutorial.md) -- Orchestrate parallel workflows, `forEach`, and `finally` (`STEP 03 OF 06`)
4. [CEL Expressions Tutorial](cel-tutorial.md) -- Filter, transform, and validate data with CEL (`STEP 04 OF 06`)
5. [Go Templates Tutorial](go-templates-tutorial.md) -- Generate files and manifests with Go templates (`STEP 05 OF 06`)
6. [Catalog Tutorial](catalog-tutorial.md) -- Package, share, and run versioned solutions via OCI (`STEP 06 OF 06`)

## Hands-On Workspace

Every file-backed tutorial ships in the `tutorials` catalog solution so you can materialize runnable labs into a clean local directory without cloning the repository:

~~~shell
# Default: creates ./scafctl-tutorials/ cleanly in CWD
scafctl run solution tutorials

# Write directly into the current directory (or a custom directory with ~ expansion)
scafctl run solution tutorials --output-dir .
scafctl run solution tutorials --output-dir ~/labs

# Materialize a single track, or select parameters interactively
scafctl run solution tutorials track=getting-started/01-getting-started
scafctl run solution tutorials --interactive-params

# Clean up the generated workspace when finished
scafctl run solution tutorials -a clean
~~~

### Running Tracks (`cd` vs `-C`)

Each lab runs with its own folder as the working directory so auto-discovery and generated files stay isolated. Either `cd` into a track folder, or stay in `scafctl-tutorials/` and pass `-C <track>` (`--cwd <track>`):

~~~shell
cd scafctl-tutorials

# Option 1: enter a track folder (matches commands on individual tutorial pages)
cd getting-started/01-getting-started
scafctl run solution -f hello.yaml
cd ../..

# Option 2: stay in scafctl-tutorials/ and target any track with -C
scafctl -C getting-started/01-getting-started run solution -f hello.yaml
scafctl -C core/auto-discovery run solution
scafctl -C operations/config config view --config minimal-config.yaml
~~~

## Where to Go Next

- [Concepts](../concepts/_index.md) -- Understand the mental model, execution lifecycle, and glossary
- [How-To Guides](../guides/_index.md) -- Task-focused guides for auth, state, testing, templates, packaging, and API mode
- [Cookbooks](../cookbooks/_index.md) -- Starter recipes (`scafctl get examples`) and catalog solutions
- [Reference](../reference/_index.md) -- CLI grammar, provider reference, and REST API endpoints
