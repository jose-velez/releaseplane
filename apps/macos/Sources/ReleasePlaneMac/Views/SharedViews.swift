import AppKit
import ReleasePlaneKit
import SwiftUI
import UniformTypeIdentifiers

@MainActor
enum ProjectPicker {
  struct Selection {
    let repositoryPath: String
    let profilePath: String?
  }

  static func chooseRegistration() -> Selection? {
    let choice = NSAlert()
    choice.messageText = "Add a ReleasePlane Project"
    choice.informativeText = "Use release policy committed in the repository, or choose an operator-owned local profile stored elsewhere."
    choice.addButton(withTitle: "External Local Profile")
    choice.addButton(withTitle: "Repository Manifest")
    choice.addButton(withTitle: "Cancel")

    let response = choice.runModal()
    guard response != .alertThirdButtonReturn else { return nil }
    let usesExternalProfile = response == .alertFirstButtonReturn

    let panel = NSOpenPanel()
    panel.title = "Add a ReleasePlane Project"
    panel.message = usesExternalProfile
      ? "Choose the Git repository or worktree this local profile controls."
      : "Choose a project directory containing .releaseplane/project.yaml."
    panel.prompt = "Choose Repository"
    panel.canChooseFiles = false
    panel.canChooseDirectories = true
    panel.allowsMultipleSelection = false
    panel.canCreateDirectories = false
    panel.resolvesAliases = true
    guard panel.runModal() == .OK, let repositoryPath = panel.url?.path else { return nil }
    guard usesExternalProfile else {
      return Selection(repositoryPath: repositoryPath, profilePath: nil)
    }

    let profilePanel = NSOpenPanel()
    profilePanel.title = "Choose a ReleasePlane Local Profile"
    profilePanel.message = "Choose the YAML profile to approve. It must be stored outside the target repository."
    profilePanel.prompt = "Choose Profile"
    profilePanel.canChooseFiles = true
    profilePanel.canChooseDirectories = false
    profilePanel.allowsMultipleSelection = false
    profilePanel.canCreateDirectories = false
    profilePanel.resolvesAliases = true
    profilePanel.allowedContentTypes = ["yaml", "yml"].compactMap {
      UTType(filenameExtension: $0)
    }
    guard profilePanel.runModal() == .OK, let profilePath = profilePanel.url?.path else { return nil }
    return Selection(repositoryPath: repositoryPath, profilePath: profilePath)
  }
}

struct ContentModeToggle: View {
  let presentation: PresentationSettings

  var body: some View {
    Toggle(
      "Content Mode",
      isOn: Binding(
        get: { presentation.contentModeEnabled },
        set: { presentation.contentModeEnabled = $0 }
      )
    )
    .toggleStyle(.switch)
    .controlSize(.small)
    .help("Replace project details with presentation-safe aliases")
  }
}

struct StatusPill: View {
  let state: AggregateReleaseState

  var body: some View {
    Label(state.displayName, systemImage: state.symbolName)
      .font(.caption.weight(.semibold))
      .foregroundStyle(state.tint)
      .padding(.horizontal, 9)
      .padding(.vertical, 5)
      .background(state.tint.opacity(0.12), in: Capsule())
  }
}

struct RunActionButtons: View {
  let project: Project
  let model: ReleasePlaneModel
  let presentation: PresentationSettings
  var compact = false

  var body: some View {
    HStack(spacing: compact ? 4 : 8) {
      actionButton(for: .review)
      actionButton(for: .validate)

      switch project.shipTargetSelection {
      case .choose(let environments):
        shipTargetMenu(environments: environments)
      case .automatic, .fixed:
        actionButton(for: .ship)
      }
    }
  }

  private func actionButton(
    for intent: RunIntent,
    selectedEnvironment: String? = nil
  ) -> some View {
    Button {
      start(intent, selectedEnvironment: selectedEnvironment)
    } label: {
      actionLabel(for: intent)
    }
    .buttonStyle(.bordered)
    .controlSize(.small)
    .tint(intent == .ship ? Color.blue : Color.accentColor)
    .help(helpText(for: intent))
    .disabled(isDisabled(intent))
  }

  private func shipTargetMenu(environments: [String]) -> some View {
    Menu {
      ForEach(Array(environments.enumerated()), id: \.offset) { _, environment in
        Button {
          start(.ship, selectedEnvironment: environment)
        } label: {
          Text(
            presentation.environmentName(
              environment,
              projects: model.projects,
              runs: model.runs
            )
          )
        }
      }
    } label: {
      actionLabel(for: .ship)
    }
    .menuStyle(.borderlessButton)
    .controlSize(.small)
    .tint(.blue)
    .help("Choose a deployment target for \(displayProjectName)")
    .disabled(isDisabled(.ship))
  }

  @ViewBuilder
  private func actionLabel(for intent: RunIntent) -> some View {
    if model.isStarting(projectID: project.id, intent: intent) {
      ProgressView()
        .controlSize(.small)
        .frame(minWidth: compact ? 20 : 64)
    } else if compact {
      Image(systemName: intent.symbolName)
        .frame(width: 20, height: 18)
    } else {
      Label(intent.displayName, systemImage: intent.symbolName)
    }
  }

  private func start(_ intent: RunIntent, selectedEnvironment: String? = nil) {
    let selection = project.actionSelection(
      for: intent,
      selectedEnvironment: selectedEnvironment
    )
    Task {
      await model.startRun(
        projectID: project.id,
        intent: intent,
        branch: selection.branch,
        environment: selection.environment
      )
    }
  }

  private func helpText(for intent: RunIntent) -> String {
    "Start a \(intent.displayName.lowercased()) run for \(displayProjectName)"
  }

  private var displayProjectName: String {
    presentation.projectName(for: project, projects: model.projects)
  }

  private func isDisabled(_ intent: RunIntent) -> Bool {
    !model.isOnline
      || !project.approved
      || model.isStarting(projectID: project.id, intent: intent)
  }
}

struct ApprovalActionButtons: View {
  let approval: Approval
  let model: ReleasePlaneModel
  var compact = false

  var body: some View {
    HStack(spacing: compact ? 5 : 8) {
      if model.isResolving(approvalID: approval.id) {
        ProgressView()
          .controlSize(.small)
          .frame(minWidth: compact ? 46 : 88)
      } else {
        Button(role: .destructive) {
          Task {
            await model.resolveApproval(id: approval.id, approved: false)
          }
        } label: {
          if compact {
            Image(systemName: "xmark")
          } else {
            Label("Reject", systemImage: "xmark")
          }
        }
        .help("Reject this release gate")

        Button {
          Task {
            await model.resolveApproval(id: approval.id, approved: true)
          }
        } label: {
          if compact {
            Image(systemName: "checkmark")
          } else {
            Label("Approve", systemImage: "checkmark")
          }
        }
        .tint(.blue)
        .help("Approve this release gate")
      }
    }
    .buttonStyle(.bordered)
    .controlSize(.small)
    .disabled(approval.status != .pending || model.isResolving(approvalID: approval.id))
  }
}

struct CompactRunRow: View {
  let run: ReleaseRun
  let projectName: String

  var body: some View {
    HStack(spacing: 10) {
      Image(systemName: run.status.symbolName)
        .foregroundStyle(run.status.tint)
        .frame(width: 18)

      VStack(alignment: .leading, spacing: 2) {
        Text(projectName)
          .font(.subheadline.weight(.medium))
          .lineLimit(1)
        Text("\(run.intent.displayName) · \(run.status.displayName)")
          .font(.caption)
          .foregroundStyle(.secondary)
      }

      Spacer(minLength: 8)

      Text(run.createdAt, style: .relative)
        .font(.caption2)
        .foregroundStyle(.tertiary)
    }
    .padding(.vertical, 4)
  }
}
