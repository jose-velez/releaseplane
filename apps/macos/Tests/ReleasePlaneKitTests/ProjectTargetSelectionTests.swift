import Foundation
import Testing

@testable import ReleasePlaneKit

@Suite("Project action target selection")
struct ProjectTargetSelectionTests {
  @Test("No configured environment leaves Ship on the repository default")
  func automaticShipTarget() {
    let project = makeProject(environments: [])

    #expect(project.shipTargetSelection == .automatic)
    #expect(
      project.actionSelection(for: .ship)
        == RunActionSelection(branch: nil, environment: nil)
    )
  }

  @Test("A sole configured environment is selected automatically")
  func fixedShipTarget() {
    let project = makeProject(environments: ["production"])

    #expect(project.shipTargetSelection == .fixed("production"))
    #expect(
      project.actionSelection(for: .ship)
        == RunActionSelection(branch: nil, environment: "production")
    )
  }

  @Test("Multiple environments require a choice while review and validation remain one-click")
  func selectableShipTarget() {
    let project = makeProject(environments: ["staging", "production"])

    #expect(project.shipTargetSelection == .choose(["staging", "production"]))
    #expect(project.actionSelection(for: .ship).environment == nil)
    #expect(
      project.actionSelection(for: .ship, selectedEnvironment: "production")
        == RunActionSelection(branch: nil, environment: "production")
    )
    #expect(
      project.actionSelection(for: .review, selectedEnvironment: "production")
        == RunActionSelection(branch: nil, environment: nil)
    )
    #expect(
      project.actionSelection(for: .validate, selectedEnvironment: "production")
        == RunActionSelection(branch: nil, environment: nil)
    )
  }

  @Test("The default branch is not submitted unless a branch is explicitly selected")
  func branchSelection() {
    let project = makeProject(environments: ["production"])

    #expect(project.defaultBranch == "main")
    #expect(project.actionSelection(for: .validate).branch == nil)
    #expect(
      project.actionSelection(for: .validate, selectedBranch: "feature/current").branch
        == "feature/current"
    )
  }

  private func makeProject(environments: [String]) -> Project {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    return Project(
      id: "portal",
      name: "Portal",
      path: "/work/portal",
      defaultBranch: "main",
      environments: environments,
      forge: "github",
      approved: true,
      manifestDigest: "digest",
      createdAt: now,
      updatedAt: now
    )
  }
}
