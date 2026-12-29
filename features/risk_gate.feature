Feature: Scoring a pull request

  Scenario: A small change by a person is tier 1
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And the pull request is already labelled "risk:tier-2" and "documentation"
    When risk-gate scores the pull request
    Then it succeeds with tier 1
    And one "risk-gate" check run for tier 1 is published on the head commit
    And the only tier label on the pull request is "risk:tier-1"
    And the label "documentation" is still on the pull request

  Scenario: A Renovate patch update is tier 0
    Given a Renovate pull request that moves a dependency from "1.4.2" to "1.4.3"
    When risk-gate scores the pull request
    Then it succeeds with tier 0
    And one "risk-gate" check run for tier 0 is published on the head commit
    And the only tier label on the pull request is "risk:tier-0"

  Scenario: A change to a protected path is tier 2
    Given a person's pull request that changes "auth/login.go" by 8 lines
    And the pull request is already labelled "risk:tier-1" and "documentation"
    When risk-gate scores the pull request
    Then it succeeds with tier 2
    And one "risk-gate" check run for tier 2 is published on the head commit
    And the only tier label on the pull request is "risk:tier-2"

  Scenario: A pull request from a fork gets no check run and no label
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And the pull request comes from a fork
    When risk-gate scores the pull request
    Then it succeeds with tier 1
    And nothing is written to GitHub

  Scenario: GitHub failing gives a clear failure and no tier
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And GitHub answers 500 twice and then keeps answering 403
    When risk-gate scores the pull request
    Then it fails saying "fetching pull request: github GET /repos/acme/widgets/pulls/7: status 403"
    And GitHub was asked 3 times
    And no tier is reported or published

  Scenario: A check run that cannot be published fails the run
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And GitHub answers 500 to every attempt to create a check run
    When risk-gate scores the pull request
    Then it fails saying "publishing check run: github POST /repos/acme/widgets/check-runs: status 500"
    And no tier is reported or published

  Scenario: A read-only token in shadow mode still reports the tier but publishes nothing
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And GitHub answers 403 to every attempt to create a check run
    When risk-gate scores the pull request
    Then it succeeds with tier 1
    And it logs "::warning::read-only token, check run and label skipped"
    And nothing is written to GitHub

  Scenario: A label that cannot be changed is only logged
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And the pull request is already labelled "risk:tier-2" and "documentation"
    And GitHub answers 403 to every label change
    When risk-gate scores the pull request
    Then it succeeds with tier 1
    And it logs "tier label not applied"
    And one "risk-gate" check run for tier 1 is published on the head commit
    And the only tier label on the pull request is "risk:tier-2"

  Scenario: The decision written to disk matches the published schema
    Given a person's pull request that changes "auth/login.go" by 8 lines
    When risk-gate scores the pull request
    Then the decision on disk matches the schema

  Scenario: Classifying with no API key records a skip
    Given a person's pull request that changes "pkg/format.go" by 8 lines
    And risk-gate has scored the pull request
    When risk-gate classifies the pull request with no API key
    Then it succeeds saying "ai skipped (skip reason no_key)"
    And the AI record on disk says it was skipped because "no_key"
    And the only thing written to GitHub is a neutral "risk-gate-ai" check run
