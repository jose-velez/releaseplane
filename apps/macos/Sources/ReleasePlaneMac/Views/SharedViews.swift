import AppKit
import ReleasePlaneKit
import SwiftUI

@MainActor
enum ProjectPicker {
  static func chooseDirectory() -> String? {
    let panel = NSOpenPanel()
    panel.title = "Add a ReleasePlane Project"
    panel.message = "Choose a project directory containing a releaseplane.yaml manifest."
    panel.prompt = "Add Project"
    panel.canChooseFiles = false
    panel.canChooseDirectories = true
    panel.allowsMultipleSelection = false
    panel.canCreateDirectories = false
    panel.resolvesAliases = true
    return panel.runModal() == .OK ? panel.url?.path : nil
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
      ForEach(RunIntent.allCases) { intent in
        Button {
          Task {
            await model.startRun(
              projectID: project.id,
              intent: intent,
              branch: project.defaultBranch,
              environment: intent == .ship ? "production" : nil
            )
          }
        } label: {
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
        .buttonStyle(.bordered)
        .controlSize(.small)
        .tint(intent == .ship ? Color.blue : Color.accentColor)
        .help(helpText(for: intent))
        .disabled(isDisabled(intent))
      }
    }
  }

  private func helpText(for intent: RunIntent) -> String {
    let projectName = presentation.projectName(for: project, projects: model.projects)
    return "Start a \(intent.displayName.lowercased()) run for \(projectName)"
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
