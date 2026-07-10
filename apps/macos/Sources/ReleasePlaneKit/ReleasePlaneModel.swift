import Foundation
import Observation

@MainActor
@Observable
public final class ReleasePlaneModel {
  public private(set) var health: DaemonHealth?
  public private(set) var projects: [Project] = []
  public private(set) var runs: [ReleaseRun] = []
  public private(set) var approvals: [Approval] = []
  public private(set) var isOnline = false
  public private(set) var hasLoaded = false
  public private(set) var isRefreshing = false
  public private(set) var isAddingProject = false
  public private(set) var lastUpdated: Date?
  public private(set) var lastError: String?

  private let service: any ReleasePlaneServing
  private let pollInterval: Duration
  private var pollingTask: Task<Void, Never>?
  private var pendingActions: Set<String> = []
  private var pendingApprovalActions: Set<String> = []

  public init(
    service: any ReleasePlaneServing,
    pollInterval: Duration = .seconds(5)
  ) {
    self.service = service
    self.pollInterval = pollInterval
  }

  public var aggregateState: AggregateReleaseState {
    guard hasLoaded else { return .connecting }
    guard isOnline else { return .offline }
    if !pendingApprovals.isEmpty { return .warning }
    if runs.contains(where: \.status.isActive) { return .running }
    if runs.first?.status.isWarning == true { return .warning }
    if runs.first?.status == .succeeded { return .success }
    return .idle
  }

  public var activeRunCount: Int {
    runs.count(where: \.status.isActive)
  }

  public var pendingApprovals: [Approval] {
    approvals.filter { $0.status == .pending }
  }

  public func projectName(for projectID: String) -> String {
    projects.first(where: { $0.id == projectID })?.name ?? projectID
  }

  public func isStarting(projectID: String, intent: RunIntent) -> Bool {
    pendingActions.contains(actionKey(projectID: projectID, intent: intent))
  }

  public func isResolving(approvalID: String) -> Bool {
    pendingApprovalActions.contains(approvalID)
  }

  public func startPolling() {
    guard pollingTask == nil else { return }
    pollingTask = Task { [weak self] in
      guard let self else { return }
      await refresh()
      while !Task.isCancelled {
        do {
          try await Task.sleep(for: pollInterval)
        } catch {
          return
        }
        await refresh()
      }
    }
  }

  public func stopPolling() {
    pollingTask?.cancel()
    pollingTask = nil
  }

  public func refresh() async {
    guard !isRefreshing else { return }
    isRefreshing = true
    defer {
      isRefreshing = false
      hasLoaded = true
    }

    do {
      async let health = service.health()
      async let projects = service.projects()
      async let runs = service.runs()
      async let approvals = service.approvals()
      let snapshot = try await (health, projects, runs, approvals)
      self.health = snapshot.0
      self.projects = snapshot.1.sorted {
        $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
      }
      self.runs = snapshot.2.sorted { $0.createdAt > $1.createdAt }
      self.approvals = snapshot.3.sorted { $0.requestedAt > $1.requestedAt }
      isOnline = snapshot.0.isHealthy
      lastError = snapshot.0.isHealthy ? nil : "Daemon health is \(snapshot.0.status)."
      lastUpdated = Date()
    } catch {
      isOnline = false
      lastError = error.localizedDescription
    }
  }

  @discardableResult
  public func registerProject(path: String, profilePath: String? = nil) async -> Project? {
    guard !isAddingProject else { return nil }
    let path = path.trimmingCharacters(in: .whitespacesAndNewlines)
    guard !path.isEmpty else { return nil }

    isAddingProject = true
    defer { isAddingProject = false }

    do {
      let project = try await service.registerProject(
        RegisterProjectRequest(path: path, profilePath: profilePath)
      )
      projects.removeAll { $0.id == project.id }
      projects.append(project)
      projects.sort {
        $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
      }
      isOnline = true
      hasLoaded = true
      lastError = nil
      lastUpdated = Date()
      return project
    } catch {
      lastError = error.localizedDescription
      return nil
    }
  }

  @discardableResult
  public func startRun(
    projectID: String,
    intent: RunIntent,
    branch: String? = nil,
    environment: String? = nil
  ) async -> ReleaseRun? {
    let key = actionKey(projectID: projectID, intent: intent)
    guard !pendingActions.contains(key) else { return nil }
    pendingActions.insert(key)
    defer { pendingActions.remove(key) }

    do {
      let run = try await service.createRun(
        CreateRunRequest(
          projectId: projectID,
          intent: intent,
          branch: branch,
          environment: environment
        )
      )
      runs.removeAll { $0.id == run.id }
      runs.insert(run, at: 0)
      isOnline = true
      hasLoaded = true
      lastError = nil
      return run
    } catch {
      lastError = error.localizedDescription
      return nil
    }
  }

  @discardableResult
  public func resolveApproval(
    id: String,
    approved: Bool,
    comment: String = ""
  ) async -> Approval? {
    guard !pendingApprovalActions.contains(id) else { return nil }
    pendingApprovalActions.insert(id)
    defer { pendingApprovalActions.remove(id) }

    do {
      let approval = try await service.resolveApproval(
        id: id,
        decision: ApprovalDecisionRequest(
          approved: approved,
          actor: "mac-app",
          comment: comment
        )
      )
      approvals.removeAll { $0.id == approval.id }
      approvals.append(approval)
      approvals.sort { $0.requestedAt > $1.requestedAt }
      isOnline = true
      hasLoaded = true
      lastError = nil
      lastUpdated = Date()
      return approval
    } catch {
      lastError = error.localizedDescription
      return nil
    }
  }

  private func actionKey(projectID: String, intent: RunIntent) -> String {
    "\(projectID):\(intent.rawValue)"
  }
}
