import Foundation

public struct DaemonHealth: Codable, Equatable, Sendable {
  public let status: String
  public let version: String
  public let time: Date

  public init(status: String, version: String, time: Date) {
    self.status = status
    self.version = version
    self.time = time
  }

  public var isHealthy: Bool {
    ["ok", "healthy", "ready"].contains(status.lowercased())
  }
}

public struct Project: Equatable, Identifiable, Sendable {
  public let id: String
  public let name: String
  public let path: String
  public let defaultBranch: String
  public let environments: [String]
  public let forge: String
  public let approved: Bool
  public let manifestDigest: String
  public let manifestSource: String
  public let profilePath: String?
  public let createdAt: Date
  public let updatedAt: Date

  public init(
    id: String,
    name: String,
    path: String,
    defaultBranch: String,
    environments: [String] = [],
    forge: String,
    approved: Bool,
    manifestDigest: String,
    manifestSource: String = "repository",
    profilePath: String? = nil,
    createdAt: Date,
    updatedAt: Date
  ) {
    self.id = id
    self.name = name
    self.path = path
    self.defaultBranch = defaultBranch
    self.environments = environments
    self.forge = forge
    self.approved = approved
    self.manifestDigest = manifestDigest
    self.manifestSource = manifestSource
    self.profilePath = profilePath
    self.createdAt = createdAt
    self.updatedAt = updatedAt
  }
}

extension Project: Codable {
  private enum CodingKeys: String, CodingKey {
    case id
    case name
    case path
    case defaultBranch
    case environments
    case forge
    case approved
    case manifestDigest
    case manifestSource
    case profilePath
    case createdAt
    case updatedAt
  }

  public init(from decoder: Decoder) throws {
    let container = try decoder.container(keyedBy: CodingKeys.self)
    id = try container.decode(String.self, forKey: .id)
    name = try container.decode(String.self, forKey: .name)
    path = try container.decode(String.self, forKey: .path)
    defaultBranch = try container.decode(String.self, forKey: .defaultBranch)
    environments = try container.decodeIfPresent([String].self, forKey: .environments) ?? []
    forge = try container.decode(String.self, forKey: .forge)
    approved = try container.decode(Bool.self, forKey: .approved)
    manifestDigest = try container.decode(String.self, forKey: .manifestDigest)
    manifestSource = try container.decodeIfPresent(String.self, forKey: .manifestSource)
      ?? "repository"
    profilePath = try container.decodeIfPresent(String.self, forKey: .profilePath)
    createdAt = try container.decode(Date.self, forKey: .createdAt)
    updatedAt = try container.decode(Date.self, forKey: .updatedAt)
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.container(keyedBy: CodingKeys.self)
    try container.encode(id, forKey: .id)
    try container.encode(name, forKey: .name)
    try container.encode(path, forKey: .path)
    try container.encode(defaultBranch, forKey: .defaultBranch)
    try container.encode(environments, forKey: .environments)
    try container.encode(forge, forKey: .forge)
    try container.encode(approved, forKey: .approved)
    try container.encode(manifestDigest, forKey: .manifestDigest)
    try container.encode(manifestSource, forKey: .manifestSource)
    try container.encodeIfPresent(profilePath, forKey: .profilePath)
    try container.encode(createdAt, forKey: .createdAt)
    try container.encode(updatedAt, forKey: .updatedAt)
  }
}

public enum RunIntent: String, Codable, CaseIterable, Identifiable, Sendable {
  case review
  case validate
  case ship

  public var id: Self { self }

  public var displayName: String {
    switch self {
    case .review: "Review"
    case .validate: "Validate"
    case .ship: "Ship"
    }
  }
}

public enum ShipTargetSelection: Equatable, Sendable {
  case automatic
  case fixed(String)
  case choose([String])
}

public struct RunActionSelection: Equatable, Sendable {
  public let branch: String?
  public let environment: String?

  public init(branch: String?, environment: String?) {
    self.branch = branch
    self.environment = environment
  }
}

extension Project {
  public var shipTargetSelection: ShipTargetSelection {
    switch environments.count {
    case 0: .automatic
    case 1: .fixed(environments[0])
    default: .choose(environments)
    }
  }

  public func actionSelection(
    for intent: RunIntent,
    selectedBranch: String? = nil,
    selectedEnvironment: String? = nil
  ) -> RunActionSelection {
    let environment: String?
    if intent != .ship {
      environment = nil
    } else if let selectedEnvironment {
      environment = selectedEnvironment
    } else if case .fixed(let soleEnvironment) = shipTargetSelection {
      environment = soleEnvironment
    } else {
      environment = nil
    }
    return RunActionSelection(branch: selectedBranch, environment: environment)
  }
}

public enum RunStatus: Hashable, Sendable {
  case queued
  case running
  case succeeded
  case failed
  case cancelled
  case interrupted
  case unknown(String)

  public init(rawValue: String) {
    switch rawValue {
    case "queued": self = .queued
    case "running": self = .running
    case "succeeded": self = .succeeded
    case "failed": self = .failed
    case "cancelled": self = .cancelled
    case "interrupted": self = .interrupted
    default: self = .unknown(rawValue)
    }
  }

  public var rawValue: String {
    switch self {
    case .queued: "queued"
    case .running: "running"
    case .succeeded: "succeeded"
    case .failed: "failed"
    case .cancelled: "cancelled"
    case .interrupted: "interrupted"
    case .unknown(let value): value
    }
  }

  public var displayName: String {
    rawValue.replacingOccurrences(of: "_", with: " ").capitalized
  }

  public var isActive: Bool {
    [
      "queued", "running", "preparing", "reviewing", "repairing", "testing",
      "awaiting_approval", "merging", "deploying", "verifying", "cancelling",
    ].contains(rawValue)
  }

  public var isTerminal: Bool {
    self == .succeeded || self == .failed || self == .cancelled || self == .interrupted
  }

  public var isWarning: Bool {
    self == .failed || self == .interrupted
  }
}

extension RunStatus: Codable {
  public init(from decoder: Decoder) throws {
    let container = try decoder.singleValueContainer()
    self.init(rawValue: try container.decode(String.self))
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.singleValueContainer()
    try container.encode(rawValue)
  }
}

public struct RunStepStatus: Hashable, Sendable {
  public let rawValue: String

  public init(rawValue: String) {
    self.rawValue = rawValue
  }

  public var displayName: String {
    rawValue.replacingOccurrences(of: "_", with: " ").capitalized
  }

  public var isActive: Bool { rawValue == "running" }
  public var isComplete: Bool { rawValue == "succeeded" || rawValue == "skipped" }
  public var isFailure: Bool { rawValue == "failed" || rawValue == "interrupted" }
}

extension RunStepStatus: Codable {
  public init(from decoder: Decoder) throws {
    let container = try decoder.singleValueContainer()
    self.init(rawValue: try container.decode(String.self))
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.singleValueContainer()
    try container.encode(rawValue)
  }
}

public struct RunStep: Codable, Equatable, Identifiable, Sendable {
  public let id: String
  public let name: String
  public let status: RunStepStatus
  public let exitCode: Int?
  public let error: String?
  public let output: String?
  public let review: ReviewReport?
  public let reviews: [ReviewReport]?
  public let repairBranch: String?
  public let startedAt: Date?
  public let finishedAt: Date?

  public init(
    id: String,
    name: String,
    status: RunStepStatus,
    exitCode: Int? = nil,
    error: String? = nil,
    output: String? = nil,
    review: ReviewReport? = nil,
    reviews: [ReviewReport]? = nil,
    repairBranch: String? = nil,
    startedAt: Date? = nil,
    finishedAt: Date? = nil
  ) {
    self.id = id
    self.name = name
    self.status = status
    self.exitCode = exitCode
    self.error = error
    self.output = output
    self.review = review
    self.reviews = reviews
    self.repairBranch = repairBranch
    self.startedAt = startedAt
    self.finishedAt = finishedAt
  }

  public var reviewHistory: [ReviewReport] {
    if let reviews, !reviews.isEmpty { return reviews }
    return review.map { [$0] } ?? []
  }
}

public enum ReviewSeverity: String, Codable, CaseIterable, Sendable {
  case critical
  case high
  case medium
  case low
}

public struct ReviewFinding: Codable, Equatable, Identifiable, Sendable {
  public let severity: ReviewSeverity
  public let title: String
  public let body: String
  public let file: String?
  public let line: Int?
  public let confidence: Double
  public let blocking: Bool

  public var id: String {
    "\(severity.rawValue):\(file ?? ""):\(line ?? 0):\(title)"
  }

  public init(
    severity: ReviewSeverity,
    title: String,
    body: String,
    file: String? = nil,
    line: Int? = nil,
    confidence: Double,
    blocking: Bool
  ) {
    self.severity = severity
    self.title = title
    self.body = body
    self.file = file
    self.line = line
    self.confidence = confidence
    self.blocking = blocking
  }
}

public struct ReviewReport: Codable, Equatable, Sendable {
  public let summary: String
  public let findings: [ReviewFinding]

  public init(summary: String, findings: [ReviewFinding]) {
    self.summary = summary
    self.findings = findings
  }

  public var blockingCount: Int {
    findings.count(where: \.blocking)
  }
}

public enum DeploymentStatus: Hashable, Sendable {
  case started
  case succeeded
  case failed
  case interrupted
  case unknown(String)

  public init(rawValue: String) {
    switch rawValue {
    case "started": self = .started
    case "succeeded": self = .succeeded
    case "failed": self = .failed
    case "interrupted": self = .interrupted
    default: self = .unknown(rawValue)
    }
  }

  public var rawValue: String {
    switch self {
    case .started: "started"
    case .succeeded: "succeeded"
    case .failed: "failed"
    case .interrupted: "interrupted"
    case .unknown(let value): value
    }
  }
}

extension DeploymentStatus: Codable {
  public init(from decoder: Decoder) throws {
    let container = try decoder.singleValueContainer()
    self.init(rawValue: try container.decode(String.self))
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.singleValueContainer()
    try container.encode(rawValue)
  }
}

public struct DeploymentReceipt: Codable, Equatable, Identifiable, Sendable {
  public let id: String
  public let runId: String
  public let environment: String
  public let adapter: String
  public let status: DeploymentStatus
  public let baseSha: String?
  public let headSha: String?
  public let testedTreeSha: String?
  public let artifactDigest: String?
  public let mergeSha: String?
  public let deployedSha: String?
  public let verified: Bool
  public let payload: JSONValue
  public let createdAt: Date
  public let verifiedAt: Date?

  public init(
    id: String,
    runId: String,
    environment: String,
    adapter: String,
    status: DeploymentStatus,
    baseSha: String? = nil,
    headSha: String? = nil,
    testedTreeSha: String? = nil,
    artifactDigest: String? = nil,
    mergeSha: String? = nil,
    deployedSha: String? = nil,
    verified: Bool,
    payload: JSONValue = .object([:]),
    createdAt: Date,
    verifiedAt: Date? = nil
  ) {
    self.id = id
    self.runId = runId
    self.environment = environment
    self.adapter = adapter
    self.status = status
    self.baseSha = baseSha
    self.headSha = headSha
    self.testedTreeSha = testedTreeSha
    self.artifactDigest = artifactDigest
    self.mergeSha = mergeSha
    self.deployedSha = deployedSha
    self.verified = verified
    self.payload = payload
    self.createdAt = createdAt
    self.verifiedAt = verifiedAt
  }
}

public struct ReleaseRun: Equatable, Identifiable, Sendable {
  public let id: String
  public let projectId: String
  public let intent: RunIntent
  public let status: RunStatus
  public let branch: String
  public let environment: String
  public let createdAt: Date
  public let startedAt: Date?
  public let finishedAt: Date?
  public let error: String?
  public let steps: [RunStep]
  public let baseSha: String?
  public let headSha: String?
  public let testedTreeSha: String?
  public let artifactDigest: String?
  public let mergeSha: String?
  public let repairBranch: String?
  public let deploymentReceipts: [DeploymentReceipt]

  public init(
    id: String,
    projectId: String,
    intent: RunIntent,
    status: RunStatus,
    branch: String,
    environment: String,
    createdAt: Date,
    startedAt: Date? = nil,
    finishedAt: Date? = nil,
    error: String? = nil,
    steps: [RunStep] = [],
    baseSha: String? = nil,
    headSha: String? = nil,
    testedTreeSha: String? = nil,
    artifactDigest: String? = nil,
    mergeSha: String? = nil,
    repairBranch: String? = nil,
    deploymentReceipts: [DeploymentReceipt] = []
  ) {
    self.id = id
    self.projectId = projectId
    self.intent = intent
    self.status = status
    self.branch = branch
    self.environment = environment
    self.createdAt = createdAt
    self.startedAt = startedAt
    self.finishedAt = finishedAt
    self.error = error
    self.steps = steps
    self.baseSha = baseSha
    self.headSha = headSha
    self.testedTreeSha = testedTreeSha
    self.artifactDigest = artifactDigest
    self.mergeSha = mergeSha
    self.repairBranch = repairBranch
    self.deploymentReceipts = deploymentReceipts
  }

  public var completedStepCount: Int {
    steps.count(where: \.status.isComplete)
  }

  public var latestDeploymentReceipt: DeploymentReceipt? {
    deploymentReceipts.last
  }
}

extension ReleaseRun: Codable {
  private enum CodingKeys: String, CodingKey {
    case id
    case projectId
    case intent
    case status
    case branch
    case environment
    case createdAt
    case startedAt
    case finishedAt
    case error
    case steps
    case baseSha
    case headSha
    case testedTreeSha
    case artifactDigest
    case mergeSha
    case repairBranch
    case deploymentReceipts
  }

  public init(from decoder: Decoder) throws {
    let container = try decoder.container(keyedBy: CodingKeys.self)
    id = try container.decode(String.self, forKey: .id)
    projectId = try container.decode(String.self, forKey: .projectId)
    intent = try container.decode(RunIntent.self, forKey: .intent)
    status = try container.decode(RunStatus.self, forKey: .status)
    branch = try container.decode(String.self, forKey: .branch)
    environment = try container.decode(String.self, forKey: .environment)
    createdAt = try container.decode(Date.self, forKey: .createdAt)
    startedAt = try container.decodeIfPresent(Date.self, forKey: .startedAt)
    finishedAt = try container.decodeIfPresent(Date.self, forKey: .finishedAt)
    error = try container.decodeIfPresent(String.self, forKey: .error)
    steps = try container.decodeIfPresent([RunStep].self, forKey: .steps) ?? []
    baseSha = try container.decodeIfPresent(String.self, forKey: .baseSha)
    headSha = try container.decodeIfPresent(String.self, forKey: .headSha)
    testedTreeSha = try container.decodeIfPresent(String.self, forKey: .testedTreeSha)
    artifactDigest = try container.decodeIfPresent(String.self, forKey: .artifactDigest)
    mergeSha = try container.decodeIfPresent(String.self, forKey: .mergeSha)
    repairBranch = try container.decodeIfPresent(String.self, forKey: .repairBranch)
    deploymentReceipts =
      try container.decodeIfPresent([DeploymentReceipt].self, forKey: .deploymentReceipts) ?? []
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.container(keyedBy: CodingKeys.self)
    try container.encode(id, forKey: .id)
    try container.encode(projectId, forKey: .projectId)
    try container.encode(intent, forKey: .intent)
    try container.encode(status, forKey: .status)
    try container.encode(branch, forKey: .branch)
    try container.encode(environment, forKey: .environment)
    try container.encode(createdAt, forKey: .createdAt)
    try container.encodeIfPresent(startedAt, forKey: .startedAt)
    try container.encodeIfPresent(finishedAt, forKey: .finishedAt)
    try container.encodeIfPresent(error, forKey: .error)
    try container.encode(steps, forKey: .steps)
    try container.encodeIfPresent(baseSha, forKey: .baseSha)
    try container.encodeIfPresent(headSha, forKey: .headSha)
    try container.encodeIfPresent(testedTreeSha, forKey: .testedTreeSha)
    try container.encodeIfPresent(artifactDigest, forKey: .artifactDigest)
    try container.encodeIfPresent(mergeSha, forKey: .mergeSha)
    try container.encodeIfPresent(repairBranch, forKey: .repairBranch)
    try container.encode(deploymentReceipts, forKey: .deploymentReceipts)
  }
}

public struct ReleaseEvidenceSummary: Equatable, Sendable {
  public let testedTree: String?
  public let artifact: String?
  public let deployedSha: String?
  public let environment: String
  public let deploymentStatus: DeploymentStatus?
  public let verified: Bool?

  public init?(run: ReleaseRun) {
    guard run.status.isTerminal || run.finishedAt != nil else { return nil }

    let receipt = run.latestDeploymentReceipt
    let testedTree = Self.shortened(run.testedTreeSha ?? receipt?.testedTreeSha)
    let artifact = Self.shortened(run.artifactDigest ?? receipt?.artifactDigest)
    let deployedSha = Self.shortened(receipt?.deployedSha)

    guard testedTree != nil || artifact != nil || deployedSha != nil || receipt != nil else {
      return nil
    }

    self.testedTree = testedTree
    self.artifact = artifact
    self.deployedSha = deployedSha
    environment = receipt?.environment ?? run.environment
    deploymentStatus = receipt?.status
    verified = receipt?.verified
  }

  public var verificationLabel: String {
    guard let verified else { return "Not deployed" }
    if verified { return "Verified" }
    return switch deploymentStatus {
    case .started: "Verification pending"
    case .failed: "Deployment failed"
    case .interrupted: "Deployment outcome unknown"
    case .succeeded: "Not verified"
    case .unknown, .none: "Not verified"
    }
  }

  private static func shortened(_ value: String?) -> String? {
    guard let value else { return nil }
    let normalized = value.trimmingCharacters(in: .whitespacesAndNewlines)
    guard !normalized.isEmpty else { return nil }

    if let separator = normalized.firstIndex(of: ":") {
      let prefix = normalized[...separator]
      let digest = normalized[normalized.index(after: separator)...]
      guard digest.count > 12 else { return normalized }
      return "\(prefix)\(digest.prefix(12))…"
    }

    guard normalized.count > 12 else { return normalized }
    return "\(normalized.prefix(12))…"
  }
}

public struct ProjectListResponse: Codable, Equatable, Sendable {
  public let projects: [Project]

  public init(projects: [Project]) {
    self.projects = projects
  }
}

public struct RegisterProjectRequest: Codable, Equatable, Sendable {
  public let path: String
  public let profilePath: String?
  public let approve: Bool

  public init(path: String, profilePath: String? = nil, approve: Bool = true) {
    self.path = path
    self.profilePath = profilePath
    self.approve = approve
  }
}

public struct RunListResponse: Codable, Equatable, Sendable {
  public let runs: [ReleaseRun]

  public init(runs: [ReleaseRun]) {
    self.runs = runs
  }
}

public struct CreateRunRequest: Codable, Equatable, Sendable {
  public let projectId: String
  public let intent: RunIntent
  public let branch: String?
  public let environment: String?

  public init(
    projectId: String,
    intent: RunIntent,
    branch: String? = nil,
    environment: String? = nil
  ) {
    self.projectId = projectId
    self.intent = intent
    self.branch = branch
    self.environment = environment
  }
}

public enum ApprovalStatus: Hashable, Sendable {
  case pending
  case approved
  case rejected
  case cancelled
  case unknown(String)

  public init(rawValue: String) {
    switch rawValue {
    case "pending": self = .pending
    case "approved": self = .approved
    case "rejected": self = .rejected
    case "cancelled": self = .cancelled
    default: self = .unknown(rawValue)
    }
  }

  public var rawValue: String {
    switch self {
    case .pending: "pending"
    case .approved: "approved"
    case .rejected: "rejected"
    case .cancelled: "cancelled"
    case .unknown(let value): value
    }
  }

  public var displayName: String {
    rawValue.replacingOccurrences(of: "_", with: " ").capitalized
  }
}

extension ApprovalStatus: Codable {
  public init(from decoder: Decoder) throws {
    let container = try decoder.singleValueContainer()
    self.init(rawValue: try container.decode(String.self))
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.singleValueContainer()
    try container.encode(rawValue)
  }
}

public indirect enum JSONValue: Codable, Equatable, Sendable {
  case string(String)
  case number(Double)
  case bool(Bool)
  case object([String: JSONValue])
  case array([JSONValue])
  case null

  public init(from decoder: Decoder) throws {
    let container = try decoder.singleValueContainer()
    if container.decodeNil() {
      self = .null
    } else if let value = try? container.decode(Bool.self) {
      self = .bool(value)
    } else if let value = try? container.decode(Double.self) {
      self = .number(value)
    } else if let value = try? container.decode(String.self) {
      self = .string(value)
    } else if let value = try? container.decode([JSONValue].self) {
      self = .array(value)
    } else if let value = try? container.decode([String: JSONValue].self) {
      self = .object(value)
    } else {
      throw DecodingError.dataCorruptedError(
        in: container,
        debugDescription: "Unsupported JSON value"
      )
    }
  }

  public func encode(to encoder: Encoder) throws {
    var container = encoder.singleValueContainer()
    switch self {
    case .string(let value): try container.encode(value)
    case .number(let value): try container.encode(value)
    case .bool(let value): try container.encode(value)
    case .object(let value): try container.encode(value)
    case .array(let value): try container.encode(value)
    case .null: try container.encodeNil()
    }
  }
}

public struct Approval: Codable, Equatable, Identifiable, Sendable {
  public let id: String
  public let runId: String
  public let stepId: String?
  public let environment: String?
  public let status: ApprovalStatus
  public let requestedAt: Date
  public let resolvedAt: Date?
  public let resolvedBy: String?
  public let comment: String?
  public let payload: [String: JSONValue]

  public init(
    id: String,
    runId: String,
    stepId: String? = nil,
    environment: String? = nil,
    status: ApprovalStatus,
    requestedAt: Date,
    resolvedAt: Date? = nil,
    resolvedBy: String? = nil,
    comment: String? = nil,
    payload: [String: JSONValue] = [:]
  ) {
    self.id = id
    self.runId = runId
    self.stepId = stepId
    self.environment = environment
    self.status = status
    self.requestedAt = requestedAt
    self.resolvedAt = resolvedAt
    self.resolvedBy = resolvedBy
    self.comment = comment
    self.payload = payload
  }

  public func payloadString(_ key: String) -> String? {
    guard case .string(let value) = payload[key] else { return nil }
    let normalized = value.trimmingCharacters(in: .whitespacesAndNewlines)
    return normalized.isEmpty ? nil : normalized
  }
}

public struct ApprovalListResponse: Codable, Equatable, Sendable {
  public let approvals: [Approval]

  public init(approvals: [Approval]) {
    self.approvals = approvals
  }
}

public struct ApprovalDecisionRequest: Codable, Equatable, Sendable {
  public let approved: Bool
  public let actor: String
  public let comment: String

  public init(approved: Bool, actor: String = "mac-app", comment: String = "") {
    self.approved = approved
    self.actor = actor
    self.comment = comment
  }
}

public enum AggregateReleaseState: Sendable {
  case connecting
  case offline
  case running
  case warning
  case success
  case idle

  public var displayName: String {
    switch self {
    case .connecting: "Connecting"
    case .offline: "Daemon offline"
    case .running: "Release in progress"
    case .warning: "Attention needed"
    case .success: "All clear"
    case .idle: "Ready"
    }
  }
}
