import Foundation
import Testing

@testable import ReleasePlaneKit

@Suite("ReleasePlane observable model")
@MainActor
struct ReleasePlaneModelTests {
  @Test("Refresh publishes a sorted online snapshot")
  func refreshesSnapshot() async {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let service = StubReleasePlaneService(
      health: DaemonHealth(status: "ok", version: "0.1.0", time: now),
      projects: [
        makeProject(id: "z", name: "Zulu", now: now),
        makeProject(id: "a", name: "Alpha", now: now),
      ],
      runs: [
        makeRun(
          id: "old", projectID: "a", status: .succeeded, createdAt: now.addingTimeInterval(-20)),
        makeRun(id: "new", projectID: "z", status: .running, createdAt: now),
      ]
    )
    let model = ReleasePlaneModel(service: service, pollInterval: .seconds(60))

    await model.refresh()

    #expect(model.hasLoaded)
    #expect(model.isOnline)
    #expect(model.projects.map(\.name) == ["Alpha", "Zulu"])
    #expect(model.runs.map(\.id) == ["new", "old"])
    #expect(model.aggregateState == .running)
    #expect(model.activeRunCount == 1)
  }

  @Test("A failed refresh enters the daemon-offline state")
  func marksDaemonOffline() async {
    let service = StubReleasePlaneService(failure: StubFailure.offline)
    let model = ReleasePlaneModel(service: service)

    await model.refresh()

    #expect(model.hasLoaded)
    #expect(!model.isOnline)
    #expect(model.aggregateState == .offline)
    #expect(model.lastError != nil)
  }

  @Test("Starting a run updates recent runs and forwards intent")
  func startsRun() async {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let created = makeRun(
      id: "created",
      projectID: "portal",
      intent: .ship,
      status: .queued,
      createdAt: now
    )
    let service = StubReleasePlaneService(createdRun: created)
    let model = ReleasePlaneModel(service: service)

    let returned = await model.startRun(
      projectID: "portal",
      intent: .ship,
      branch: "feature/release",
      environment: "production"
    )

    #expect(returned?.id == "created")
    #expect(model.runs.first?.id == "created")
    #expect(model.aggregateState == .running)

    let requests = await service.createRequests()
    #expect(requests.count == 1)
    #expect(requests.first?.projectId == "portal")
    #expect(requests.first?.intent == .ship)
    #expect(requests.first?.environment == "production")
  }

  @Test("Registering a project publishes it and requests approval")
  func registersProject() async {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let registered = makeProject(id: "new-project", name: "New Project", now: now)
    let service = StubReleasePlaneService(registeredProject: registered)
    let model = ReleasePlaneModel(service: service)

    let returned = await model.registerProject(
      path: "/work/new-project",
      profilePath: "/profiles/new-project.yaml"
    )

    #expect(returned?.id == "new-project")
    #expect(model.projects.map(\.id) == ["new-project"])
    #expect(!model.isAddingProject)
    #expect(model.isOnline)

    let requests = await service.registrationRequests()
    #expect(requests == [
      RegisterProjectRequest(
        path: "/work/new-project",
        profilePath: "/profiles/new-project.yaml",
        approve: true
      ),
    ])
  }

  @Test("Resolving an approval replaces its pending state and forwards the decision")
  func resolvesApproval() async {
    let now = Date(timeIntervalSince1970: 1_783_609_200)
    let pending = makeApproval(
      id: "approval-1",
      runID: "run-1",
      status: .pending,
      now: now
    )
    let resolved = Approval(
      id: pending.id,
      runId: pending.runId,
      stepId: pending.stepId,
      environment: pending.environment,
      status: .approved,
      requestedAt: pending.requestedAt,
      resolvedAt: now.addingTimeInterval(10),
      resolvedBy: "mac-app",
      comment: "Looks good",
      payload: pending.payload
    )
    let service = StubReleasePlaneService(
      approvals: [pending],
      resolvedApproval: resolved
    )
    let model = ReleasePlaneModel(service: service)
    await model.refresh()
    #expect(model.pendingApprovals.map(\.id) == ["approval-1"])

    let returned = await model.resolveApproval(
      id: "approval-1",
      approved: true,
      comment: "Looks good"
    )

    #expect(returned?.status == .approved)
    #expect(model.approvals.first?.status == .approved)
    #expect(model.pendingApprovals.isEmpty)
    #expect(!model.isResolving(approvalID: "approval-1"))

    let decisions = await service.approvalDecisions()
    #expect(decisions.count == 1)
    #expect(decisions.first?.id == "approval-1")
    #expect(decisions.first?.decision.approved == true)
    #expect(decisions.first?.decision.actor == "mac-app")
    #expect(decisions.first?.decision.comment == "Looks good")
  }

  private func makeProject(id: String, name: String, now: Date) -> Project {
    Project(
      id: id,
      name: name,
      path: "/work/\(id)",
      defaultBranch: "main",
      forge: "github",
      approved: true,
      manifestDigest: "digest-\(id)",
      createdAt: now,
      updatedAt: now
    )
  }

  private func makeRun(
    id: String,
    projectID: String,
    intent: RunIntent = .validate,
    status: RunStatus,
    createdAt: Date
  ) -> ReleaseRun {
    ReleaseRun(
      id: id,
      projectId: projectID,
      intent: intent,
      status: status,
      branch: "feature/test",
      environment: "local",
      createdAt: createdAt
    )
  }

  private func makeApproval(
    id: String,
    runID: String,
    status: ApprovalStatus,
    now: Date
  ) -> Approval {
    Approval(
      id: id,
      runId: runID,
      stepId: "deploy",
      environment: "production",
      status: status,
      requestedAt: now,
      payload: ["target": .string("web")]
    )
  }
}

private enum StubFailure: Error {
  case offline
}

private actor StubReleasePlaneService: ReleasePlaneServing {
  private let healthValue: DaemonHealth
  private let projectValues: [Project]
  private let runValues: [ReleaseRun]
  private let approvalValues: [Approval]
  private let createdRun: ReleaseRun
  private let registeredProject: Project
  private let resolvedApproval: Approval
  private let failure: (any Error)?
  private var runRequests: [CreateRunRequest] = []
  private var projectRequests: [RegisterProjectRequest] = []
  private var decisions: [(id: String, decision: ApprovalDecisionRequest)] = []

  init(
    health: DaemonHealth = DaemonHealth(
      status: "ok",
      version: "0.1.0",
      time: Date(timeIntervalSince1970: 1_783_609_200)
    ),
    projects: [Project] = [],
    runs: [ReleaseRun] = [],
    approvals: [Approval] = [],
    createdRun: ReleaseRun = ReleaseRun(
      id: "stub-run",
      projectId: "stub-project",
      intent: .review,
      status: .queued,
      branch: "main",
      environment: "local",
      createdAt: Date(timeIntervalSince1970: 1_783_609_200)
    ),
    registeredProject: Project = Project(
      id: "stub-project",
      name: "Stub Project",
      path: "/work/stub-project",
      defaultBranch: "main",
      forge: "github",
      approved: true,
      manifestDigest: "stub-digest",
      createdAt: Date(timeIntervalSince1970: 1_783_609_200),
      updatedAt: Date(timeIntervalSince1970: 1_783_609_200)
    ),
    resolvedApproval: Approval = Approval(
      id: "stub-approval",
      runId: "stub-run",
      status: .approved,
      requestedAt: Date(timeIntervalSince1970: 1_783_609_200),
      resolvedAt: Date(timeIntervalSince1970: 1_783_609_210),
      resolvedBy: "mac-app"
    ),
    failure: (any Error)? = nil
  ) {
    self.healthValue = health
    self.projectValues = projects
    self.runValues = runs
    self.approvalValues = approvals
    self.createdRun = createdRun
    self.registeredProject = registeredProject
    self.resolvedApproval = resolvedApproval
    self.failure = failure
  }

  func health() async throws -> DaemonHealth {
    if let failure { throw failure }
    return healthValue
  }

  func projects() async throws -> [Project] {
    if let failure { throw failure }
    return projectValues
  }

  func runs() async throws -> [ReleaseRun] {
    if let failure { throw failure }
    return runValues
  }

  func approvals() async throws -> [Approval] {
    if let failure { throw failure }
    return approvalValues
  }

  func createRun(_ request: CreateRunRequest) async throws -> ReleaseRun {
    if let failure { throw failure }
    runRequests.append(request)
    return createdRun
  }

  func registerProject(_ request: RegisterProjectRequest) async throws -> Project {
    if let failure { throw failure }
    projectRequests.append(request)
    return registeredProject
  }

  func resolveApproval(
    id: String,
    decision: ApprovalDecisionRequest
  ) async throws -> Approval {
    if let failure { throw failure }
    decisions.append((id: id, decision: decision))
    return resolvedApproval
  }

  func createRequests() -> [CreateRunRequest] {
    runRequests
  }

  func registrationRequests() -> [RegisterProjectRequest] {
    projectRequests
  }

  func approvalDecisions() -> [(id: String, decision: ApprovalDecisionRequest)] {
    decisions
  }
}
