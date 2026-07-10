import Foundation
import Observation
import ReleasePlaneKit
import SwiftUI

@MainActor
@Observable
final class PresentationSettings {
  private static let contentModeKey = "ReleasePlane.ContentModeEnabled"

  var contentModeEnabled: Bool {
    didSet {
      defaults.set(contentModeEnabled, forKey: Self.contentModeKey)
    }
  }

  @ObservationIgnored private let defaults: UserDefaults

  init(defaults: UserDefaults = .standard) {
    self.defaults = defaults
    contentModeEnabled = defaults.bool(forKey: Self.contentModeKey)
  }

  func projectName(for project: Project, projects: [Project]) -> String {
    guard contentModeEnabled else { return project.name }
    return "Project \(formatted(projectIndex(for: project.id, projects: projects)))"
  }

  func projectName(for projectID: String, projects: [Project]) -> String {
    guard let project = projects.first(where: { $0.id == projectID }) else {
      return contentModeEnabled ? "Project" : projectID
    }
    return projectName(for: project, projects: projects)
  }

  func projectPath(for project: Project, projects: [Project]) -> String {
    guard contentModeEnabled else { return project.path }
    return "~/Projects/project-\(formatted(projectIndex(for: project.id, projects: projects)))"
  }

  func branchName(
    _ branch: String,
    projects: [Project],
    runs: [ReleaseRun]
  ) -> String {
    guard contentModeEnabled else { return branch }
    let branches = Set(
      projects.map(\.defaultBranch) + runs.map(\.branch) + [branch]
    )
    .filter { !$0.isEmpty }
    .sorted()
    let index = branches.firstIndex(of: branch).map { $0 + 1 } ?? 1
    return "branch-\(formatted(index))"
  }

  func environmentName(
    _ environment: String,
    projects: [Project] = [],
    runs: [ReleaseRun]
  ) -> String {
    guard contentModeEnabled else { return environment }
    let environments = Set(
      projects.flatMap(\.environments) + runs.map(\.environment) + [environment]
    )
    .filter { !$0.isEmpty }
    .sorted()
    let index = environments.firstIndex(of: environment).map { $0 + 1 } ?? 1
    return "environment-\(formatted(index))"
  }

  func stepName(_ name: String, index: Int) -> String {
    guard contentModeEnabled else { return name }
    return "Step \(formatted(index + 1))"
  }

  func approvalStepName(_ stepID: String?) -> String? {
    guard let stepID, !stepID.isEmpty else { return nil }
    return contentModeEnabled ? "Release gate" : stepID
  }

  func manifestLabel(_ digest: String) -> String {
    contentModeEnabled ? "Manifest approved" : "Manifest \(digest.shortDigest)"
  }

  func diagnosticText(_ value: String?) -> String? {
    guard let value, !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
      return nil
    }
    return contentModeEnabled
      ? "Diagnostic hidden while Content Mode is on."
      : value
  }

  func evidenceValue(_ value: String?) -> String {
    guard let value, !value.isEmpty else { return "—" }
    return contentModeEnabled ? "hidden" : value
  }

  private func projectIndex(for projectID: String, projects: [Project]) -> Int {
    let projectIDs = Set(projects.map(\.id)).sorted()
    return projectIDs.firstIndex(of: projectID).map { $0 + 1 } ?? 1
  }

  private func formatted(_ index: Int) -> String {
    String(format: "%02d", index)
  }
}

extension AggregateReleaseState {
  var symbolName: String {
    switch self {
    case .connecting: "ellipsis.circle"
    case .offline: "bolt.slash.fill"
    case .running: "arrow.triangle.2.circlepath.circle.fill"
    case .warning: "exclamationmark.triangle.fill"
    case .success: "checkmark.circle.fill"
    case .idle: "circle.grid.2x2.fill"
    }
  }

  var tint: Color {
    switch self {
    case .connecting: .secondary
    case .offline: .secondary
    case .running: .blue
    case .warning: .orange
    case .success: .green
    case .idle: .primary
    }
  }
}

extension RunIntent {
  var symbolName: String {
    switch self {
    case .review: "text.magnifyingglass"
    case .validate: "checkmark.shield"
    case .ship: "paperplane.fill"
    }
  }
}

extension RunStatus {
  var symbolName: String {
    switch self {
    case .queued: "clock.fill"
    case .running: "arrow.triangle.2.circlepath"
    case .succeeded: "checkmark.circle.fill"
    case .failed: "xmark.circle.fill"
    case .cancelled: "minus.circle.fill"
    case .interrupted: "exclamationmark.octagon.fill"
    case .unknown where isActive: "arrow.triangle.2.circlepath"
    case .unknown: "questionmark.circle.fill"
    }
  }

  var tint: Color {
    switch self {
    case .queued: .secondary
    case .running: .blue
    case .succeeded: .green
    case .failed: .red
    case .cancelled: .secondary
    case .interrupted: .orange
    case .unknown where isActive: .blue
    case .unknown: .secondary
    }
  }
}

extension RunStepStatus {
  var symbolName: String {
    if isComplete { return "checkmark.circle.fill" }
    if isFailure { return "xmark.circle.fill" }
    if isActive { return "arrow.triangle.2.circlepath" }
    return "circle"
  }

  var tint: Color {
    if isComplete { return .green }
    if isFailure { return .red }
    if isActive { return .blue }
    return .secondary
  }
}

extension ApprovalStatus {
  var symbolName: String {
    switch self {
    case .pending: "person.crop.circle.badge.questionmark"
    case .approved: "checkmark.circle.fill"
    case .rejected: "xmark.circle.fill"
    case .cancelled: "minus.circle.fill"
    case .unknown: "questionmark.circle.fill"
    }
  }

  var tint: Color {
    switch self {
    case .pending: .orange
    case .approved: .green
    case .rejected: .red
    case .cancelled: .secondary
    case .unknown: .secondary
    }
  }
}

extension String {
  var shortDigest: String {
    count > 12 ? String(prefix(12)) : self
  }
}
