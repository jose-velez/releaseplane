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

public struct Project: Codable, Equatable, Identifiable, Sendable {
  public let id: String
  public let name: String
  public let path: String
  public let defaultBranch: String
  public let forge: String
  public let approved: Bool
  public let manifestDigest: String
  public let createdAt: Date
  public let updatedAt: Date

  public init(
    id: String,
    name: String,
    path: String,
    defaultBranch: String,
    forge: String,
    approved: Bool,
    manifestDigest: String,
    createdAt: Date,
    updatedAt: Date
  ) {
    self.id = id
    self.name = name
    self.path = path
    self.defaultBranch = defaultBranch
    self.forge = forge
    self.approved = approved
    self.manifestDigest = manifestDigest
    self.createdAt = createdAt
    self.updatedAt = updatedAt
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
  public var isFailure: Bool { rawValue == "failed" }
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
  public let startedAt: Date?
  public let finishedAt: Date?

  public init(
    id: String,
    name: String,
    status: RunStepStatus,
    exitCode: Int? = nil,
    startedAt: Date? = nil,
    finishedAt: Date? = nil
  ) {
    self.id = id
    self.name = name
    self.status = status
    self.exitCode = exitCode
    self.startedAt = startedAt
    self.finishedAt = finishedAt
  }
}

public struct ReleaseRun: Codable, Equatable, Identifiable, Sendable {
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
    steps: [RunStep] = []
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
  }

  public var completedStepCount: Int {
    steps.count(where: \.status.isComplete)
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
  public let approve: Bool

  public init(path: String, approve: Bool = true) {
    self.path = path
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
