import Foundation
import Testing

@testable import ReleasePlaneKit

@Suite("Release evidence presentation")
struct ReleaseEvidenceSummaryTests {
  @Test("Presents compact verified production proof for a completed run")
  func presentsVerifiedProof() throws {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let receipt = DeploymentReceipt(
      id: "deployment-1",
      runId: "run-1",
      environment: "production",
      adapter: "command",
      status: .succeeded,
      testedTreeSha: "0123456789abcdef0123456789abcdef01234567",
      artifactDigest: "source-tree:abcdef1234567890abcdef1234567890",
      deployedSha: "fedcba9876543210fedcba9876543210fedcba98",
      verified: true,
      createdAt: now,
      verifiedAt: now
    )
    let run = ReleaseRun(
      id: "run-1",
      projectId: "portal",
      intent: .ship,
      status: .succeeded,
      branch: "main",
      environment: "staging",
      createdAt: now.addingTimeInterval(-60),
      finishedAt: now,
      testedTreeSha: receipt.testedTreeSha,
      artifactDigest: receipt.artifactDigest,
      deploymentReceipts: [receipt]
    )

    let summary = try #require(ReleaseEvidenceSummary(run: run))

    #expect(summary.testedTree == "0123456789ab…")
    #expect(summary.artifact == "source-tree:abcdef123456…")
    #expect(summary.deployedSha == "fedcba987654…")
    #expect(summary.environment == "production")
    #expect(summary.deploymentStatus == .succeeded)
    #expect(summary.verified == true)
    #expect(summary.verificationLabel == "Verified")
  }

  @Test("Does not present evidence before a run is complete")
  func omitsActiveRunEvidence() {
    let run = ReleaseRun(
      id: "run-active",
      projectId: "portal",
      intent: .ship,
      status: .running,
      branch: "main",
      environment: "production",
      createdAt: Date(),
      testedTreeSha: "0123456789abcdef"
    )

    #expect(ReleaseEvidenceSummary(run: run) == nil)
  }

  @Test("Distinguishes failed deployment evidence from missing deployment proof")
  func presentsUnverifiedStates() throws {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let failedReceipt = DeploymentReceipt(
      id: "deployment-failed",
      runId: "run-failed",
      environment: "production",
      adapter: "command",
      status: .failed,
      testedTreeSha: "tree-123",
      verified: false,
      createdAt: now
    )
    let failedRun = ReleaseRun(
      id: "run-failed",
      projectId: "portal",
      intent: .ship,
      status: .failed,
      branch: "main",
      environment: "production",
      createdAt: now,
      finishedAt: now,
      deploymentReceipts: [failedReceipt]
    )
    let validatedRun = ReleaseRun(
      id: "run-validated",
      projectId: "portal",
      intent: .validate,
      status: .succeeded,
      branch: "main",
      environment: "local",
      createdAt: now,
      finishedAt: now,
      testedTreeSha: "tree-validated"
    )

    #expect(ReleaseEvidenceSummary(run: failedRun)?.verificationLabel == "Deployment failed")
    #expect(ReleaseEvidenceSummary(run: validatedRun)?.verificationLabel == "Not deployed")
  }

  @Test("Labels interrupted deployment outcomes as unknown")
  func presentsInterruptedDeploymentOutcome() {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let receipt = DeploymentReceipt(
      id: "deployment-interrupted",
      runId: "run-interrupted",
      environment: "production",
      adapter: "digitalocean-app",
      status: .interrupted,
      verified: false,
      createdAt: now
    )
    let run = ReleaseRun(
      id: "run-interrupted",
      projectId: "portal",
      intent: .ship,
      status: .interrupted,
      branch: "main",
      environment: "production",
      createdAt: now,
      finishedAt: now,
      deploymentReceipts: [receipt]
    )

    #expect(ReleaseEvidenceSummary(run: run)?.verificationLabel == "Deployment outcome unknown")
  }
}
