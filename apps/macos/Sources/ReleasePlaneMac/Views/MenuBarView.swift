import AppKit
import ReleasePlaneKit
import SwiftUI

struct MenuBarView: View {
  @Environment(\.openWindow) private var openWindow
  let model: ReleasePlaneModel
  let presentation: PresentationSettings

  var body: some View {
    VStack(spacing: 0) {
      header

      if model.hasLoaded, model.lastError != nil {
        offlineCallout
          .padding(.horizontal, 14)
          .padding(.bottom, 10)
      }

      Divider()

      ScrollView {
        LazyVStack(alignment: .leading, spacing: 12) {
          projectsSection
          if !model.pendingApprovals.isEmpty {
            approvalsSection
          }
          runsSection
        }
        .padding(14)
      }
      .frame(maxHeight: 480)

      Divider()
      footer
    }
    .frame(width: 420)
    .task {
      model.startPolling()
    }
  }

  private var header: some View {
    HStack(spacing: 10) {
      VStack(alignment: .leading, spacing: 5) {
        Text("ReleasePlane")
          .font(.headline)
        StatusPill(state: model.aggregateState)
      }

      Spacer()

      if model.activeRunCount > 0 {
        Text("\(model.activeRunCount) active")
          .font(.caption.monospacedDigit())
          .foregroundStyle(.secondary)
      }

      Button {
        addProject()
      } label: {
        if model.isAddingProject {
          ProgressView()
            .controlSize(.small)
        } else {
          Image(systemName: "folder.badge.plus")
        }
      }
      .buttonStyle(.plain)
      .help("Add Project")
      .disabled(!model.isOnline || model.isAddingProject)

      Button {
        Task { await model.refresh() }
      } label: {
        if model.isRefreshing {
          ProgressView()
            .controlSize(.small)
        } else {
          Image(systemName: "arrow.clockwise")
        }
      }
      .buttonStyle(.plain)
      .help("Refresh")
      .disabled(model.isRefreshing)
    }
    .padding(14)
  }

  private var offlineCallout: some View {
    HStack(alignment: .top, spacing: 9) {
      Image(systemName: model.isOnline ? "exclamationmark.triangle.fill" : "bolt.slash.fill")
        .foregroundStyle(model.isOnline ? .red : .orange)
        .padding(.top, 1)
      VStack(alignment: .leading, spacing: 3) {
        Text(model.isOnline ? "Action did not complete" : "Daemon unavailable")
          .font(.subheadline.weight(.semibold))
        Text(
          presentation.diagnosticText(model.lastError)
            ?? "Start the ReleasePlane daemon, then refresh."
        )
          .font(.caption)
          .foregroundStyle(.secondary)
          .lineLimit(3)
      }
      Spacer(minLength: 0)
    }
    .padding(10)
    .background((model.isOnline ? Color.red : .orange).opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
  }

  @ViewBuilder
  private var projectsSection: some View {
    VStack(alignment: .leading, spacing: 8) {
      sectionHeader("Projects", count: model.projects.count)

      if model.projects.isEmpty {
        Text(model.hasLoaded ? "No projects registered." : "Loading projects…")
          .font(.subheadline)
          .foregroundStyle(.secondary)
          .padding(.vertical, 8)
      } else {
        ForEach(model.projects.prefix(5), id: \.id) { (project: Project) in
          HStack(spacing: 10) {
            Image(systemName: project.approved ? "folder.fill" : "folder.badge.questionmark")
              .foregroundStyle(project.approved ? Color.accentColor : .orange)
              .frame(width: 20)

            VStack(alignment: .leading, spacing: 2) {
              Text(presentation.projectName(for: project, projects: model.projects))
                .font(.subheadline.weight(.medium))
                .lineLimit(1)
              Text(
                project.approved
                  ? presentation.branchName(
                    project.defaultBranch,
                    projects: model.projects,
                    runs: model.runs
                  ) : "Approval required"
              )
              .font(.caption)
              .foregroundStyle(project.approved ? Color.secondary : Color.orange)
            }

            Spacer(minLength: 4)
            RunActionButtons(
              project: project,
              model: model,
              presentation: presentation,
              compact: true
            )
          }
          .padding(.vertical, 3)
        }
      }
    }
  }

  @ViewBuilder
  private var approvalsSection: some View {
    VStack(alignment: .leading, spacing: 7) {
      sectionHeader("Approvals", count: model.pendingApprovals.count)

      ForEach(model.pendingApprovals.prefix(5), id: \.id) { (approval: Approval) in
        HStack(spacing: 9) {
          Image(systemName: approval.status.symbolName)
            .foregroundStyle(approval.status.tint)
            .frame(width: 20)

          VStack(alignment: .leading, spacing: 2) {
            Text(projectName(for: approval))
              .font(.subheadline.weight(.medium))
              .lineLimit(1)
            Text(approvalDetail(for: approval))
              .font(.caption)
              .foregroundStyle(.secondary)
              .lineLimit(1)
          }

          Spacer(minLength: 4)
          ApprovalActionButtons(approval: approval, model: model, compact: true)
        }
        .padding(.vertical, 3)
      }
    }
  }

  @ViewBuilder
  private var runsSection: some View {
    VStack(alignment: .leading, spacing: 7) {
      sectionHeader("Recent runs", count: model.runs.count)

      if model.runs.isEmpty {
        Text(model.hasLoaded ? "No releases yet." : "Loading runs…")
          .font(.subheadline)
          .foregroundStyle(.secondary)
          .padding(.vertical, 8)
      } else {
        ForEach(model.runs.prefix(5), id: \.id) { (run: ReleaseRun) in
          CompactRunRow(
            run: run,
            projectName: presentation.projectName(
              for: run.projectId,
              projects: model.projects
            )
          )
        }
      }
    }
  }

  private func sectionHeader(_ title: String, count: Int) -> some View {
    HStack {
      Text(title.uppercased())
        .font(.caption2.weight(.semibold))
        .foregroundStyle(.secondary)
      Spacer()
      Text("\(count)")
        .font(.caption2.monospacedDigit())
        .foregroundStyle(.tertiary)
    }
  }

  private var footer: some View {
    HStack {
      Button {
        openWindow(id: "dashboard")
        NSApplication.shared.activate(ignoringOtherApps: true)
      } label: {
        Label("Open Dashboard", systemImage: "macwindow")
      }
      .buttonStyle(.borderless)

      Spacer()

      ContentModeToggle(presentation: presentation)

      Spacer()

      Button("Quit") {
        NSApplication.shared.terminate(nil)
      }
      .buttonStyle(.borderless)
    }
    .font(.subheadline)
    .padding(12)
  }

  private func addProject() {
    guard let selection = ProjectPicker.chooseRegistration() else { return }
    Task {
      await model.registerProject(
        path: selection.repositoryPath,
        profilePath: selection.profilePath
      )
    }
  }

  private func projectName(for approval: Approval) -> String {
    guard let run = model.runs.first(where: { $0.id == approval.runId }) else {
      return "Release approval"
    }
    return presentation.projectName(for: run.projectId, projects: model.projects)
  }

  private func approvalDetail(for approval: Approval) -> String {
    let run = model.runs.first(where: { $0.id == approval.runId })
    let environment = approval.environment ?? run?.environment
    let environmentName = environment.map {
      presentation.environmentName(
        $0,
        projects: model.projects,
        runs: model.runs
      )
    }
    let pullRequest = approval.payloadString("pullRequestUrl") == nil ? nil : "PR ready"
    return [presentation.approvalStepName(approval.stepId), environmentName, pullRequest]
      .compactMap { $0 }
      .joined(separator: " · ")
  }
}
