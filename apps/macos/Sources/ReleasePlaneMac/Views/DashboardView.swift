import ReleasePlaneKit
import SwiftUI

struct DashboardView: View {
  let model: ReleasePlaneModel
  let presentation: PresentationSettings

  var body: some View {
    VStack(spacing: 0) {
      dashboardHeader
      Divider()

      if model.hasLoaded, !model.isOnline, model.projects.isEmpty, model.runs.isEmpty {
        ContentUnavailableView(
          "ReleasePlane daemon is offline",
          systemImage: "bolt.slash",
          description: Text(model.lastError ?? "Start the daemon and try again.")
        )
        .frame(maxWidth: .infinity, maxHeight: .infinity)
      } else {
        ScrollView {
          LazyVStack(alignment: .leading, spacing: 24) {
            if !model.pendingApprovals.isEmpty {
              pendingApprovals
            }
            projects
            recentRuns
          }
          .padding(24)
        }
      }
    }
    .frame(minWidth: 720, minHeight: 520)
    .task {
      model.startPolling()
    }
  }

  private var dashboardHeader: some View {
    HStack(spacing: 14) {
      VStack(alignment: .leading, spacing: 4) {
        Text("ReleasePlane")
          .font(.title2.weight(.semibold))
        Text("Local review, validation, deployment, and production proof")
          .font(.subheadline)
          .foregroundStyle(.secondary)
      }

      Spacer()
      StatusPill(state: model.aggregateState)

      if let lastUpdated = model.lastUpdated {
        Text("Updated \(lastUpdated, style: .relative)")
          .font(.caption)
          .foregroundStyle(.secondary)
      }

      ContentModeToggle(presentation: presentation)

      Button {
        addProject()
      } label: {
        if model.isAddingProject {
          ProgressView()
            .controlSize(.small)
        } else {
          Label("Add Project", systemImage: "folder.badge.plus")
        }
      }
      .disabled(!model.isOnline || model.isAddingProject)

      Button {
        Task { await model.refresh() }
      } label: {
        Label("Refresh", systemImage: "arrow.clockwise")
      }
      .disabled(model.isRefreshing)
    }
    .padding(.horizontal, 24)
    .padding(.vertical, 18)
  }

  @ViewBuilder
  private var projects: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle("Projects", subtitle: "Choose what to run; policy remains with the daemon.")

      if model.projects.isEmpty {
        emptyCard("No projects registered", icon: "folder.badge.plus")
      } else {
        ForEach(model.projects) { project in
          ProjectCard(
            project: project,
            model: model,
            presentation: presentation
          )
        }
      }
    }
  }

  @ViewBuilder
  private var pendingApprovals: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle(
        "Approval needed",
        subtitle: "A release is waiting for a human decision before it can continue."
      )

      ForEach(model.pendingApprovals) { approval in
        let run = model.runs.first(where: { $0.id == approval.runId })
        ApprovalCard(
          approval: approval,
          projectName: run.map {
            presentation.projectName(for: $0.projectId, projects: model.projects)
          } ?? "Release approval",
          intent: run?.intent,
          environment: (approval.environment ?? run?.environment).map {
            presentation.environmentName($0, runs: model.runs)
          },
          model: model
        )
      }
    }
  }

  @ViewBuilder
  private var recentRuns: some View {
    VStack(alignment: .leading, spacing: 12) {
      sectionTitle("Recent runs", subtitle: "Live state from the local release control plane.")

      if model.runs.isEmpty {
        emptyCard("No runs yet", icon: "clock.arrow.circlepath")
      } else {
        ForEach(model.runs.prefix(20), id: \.id) { (run: ReleaseRun) in
          RunCard(
            run: run,
            projectName: presentation.projectName(
              for: run.projectId,
              projects: model.projects
            ),
            branchName: presentation.branchName(
              run.branch,
              projects: model.projects,
              runs: model.runs
            ),
            environmentName: presentation.environmentName(
              run.environment,
              runs: model.runs
            )
          )
        }
      }
    }
  }

  private func sectionTitle(_ title: String, subtitle: String) -> some View {
    VStack(alignment: .leading, spacing: 2) {
      Text(title)
        .font(.title3.weight(.semibold))
      Text(subtitle)
        .font(.subheadline)
        .foregroundStyle(.secondary)
    }
  }

  private func emptyCard(_ message: String, icon: String) -> some View {
    Label(message, systemImage: icon)
      .foregroundStyle(.secondary)
      .frame(maxWidth: .infinity, alignment: .leading)
      .padding(18)
      .background(.quaternary.opacity(0.4), in: RoundedRectangle(cornerRadius: 12))
  }

  private func addProject() {
    guard let path = ProjectPicker.chooseDirectory() else { return }
    Task { await model.registerProject(path: path) }
  }
}

private struct ProjectCard: View {
  let project: Project
  let model: ReleasePlaneModel
  let presentation: PresentationSettings

  var body: some View {
    HStack(spacing: 16) {
      Image(
        systemName: project.approved
          ? "shippingbox.fill" : "lock.trianglebadge.exclamationmark.fill"
      )
      .font(.title2)
      .foregroundStyle(project.approved ? Color.accentColor : .orange)
      .frame(width: 34)

      VStack(alignment: .leading, spacing: 5) {
        HStack(spacing: 8) {
          Text(presentation.projectName(for: project, projects: model.projects))
            .font(.headline)
          Text(project.forge.uppercased())
            .font(.caption2.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, 6)
            .padding(.vertical, 3)
            .background(.quaternary, in: Capsule())
          if !project.approved {
            Text("APPROVAL REQUIRED")
              .font(.caption2.weight(.bold))
              .foregroundStyle(.orange)
          }
        }

        Text(presentation.projectPath(for: project, projects: model.projects))
          .font(.caption.monospaced())
          .foregroundStyle(.secondary)
          .lineLimit(1)
          .truncationMode(.middle)

        Text(
          "Default branch: \(presentation.branchName(project.defaultBranch, projects: model.projects, runs: model.runs)) · Manifest \(project.manifestDigest.shortDigest)"
        )
        .font(.caption)
        .foregroundStyle(.tertiary)
      }

      Spacer(minLength: 12)
      RunActionButtons(project: project, model: model, presentation: presentation)
    }
    .padding(16)
    .background(.background.secondary, in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.separator.opacity(0.45), lineWidth: 1)
    }
  }
}

private struct ApprovalCard: View {
  let approval: Approval
  let projectName: String
  let intent: RunIntent?
  let environment: String?
  let model: ReleasePlaneModel

  var body: some View {
    HStack(spacing: 14) {
      Image(systemName: approval.status.symbolName)
        .font(.title2)
        .foregroundStyle(approval.status.tint)
        .frame(width: 34)

      VStack(alignment: .leading, spacing: 4) {
        Text(title)
          .font(.headline)
        HStack(spacing: 6) {
          if let stepID = approval.stepId, !stepID.isEmpty {
            Text(stepID)
          }
          if let environment, !environment.isEmpty {
            Text(environment)
          }
          Text("Requested \(approval.requestedAt, style: .relative)")
        }
        .font(.caption)
        .foregroundStyle(.secondary)
      }

      Spacer(minLength: 12)
      ApprovalActionButtons(approval: approval, model: model)
    }
    .padding(16)
    .background(.orange.opacity(0.07), in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.orange.opacity(0.3), lineWidth: 1)
    }
  }

  private var title: String {
    intent.map { "\(projectName) · \($0.displayName) approval" } ?? projectName
  }
}

private struct RunCard: View {
  let run: ReleaseRun
  let projectName: String
  let branchName: String
  let environmentName: String

  var body: some View {
    VStack(alignment: .leading, spacing: 12) {
      HStack(spacing: 10) {
        Image(systemName: run.status.symbolName)
          .foregroundStyle(run.status.tint)
          .font(.title3)

        VStack(alignment: .leading, spacing: 2) {
          Text("\(projectName) · \(run.intent.displayName)")
            .font(.headline)
          Text("\(branchName) → \(environmentName)")
            .font(.caption)
            .foregroundStyle(.secondary)
        }

        Spacer()

        Text(run.status.displayName)
          .font(.caption.weight(.semibold))
          .foregroundStyle(run.status.tint)

        Text(run.createdAt, style: .relative)
          .font(.caption)
          .foregroundStyle(.tertiary)
      }

      if !run.steps.isEmpty {
        ProgressView(
          value: Double(run.completedStepCount),
          total: Double(run.steps.count)
        )
        .tint(run.status.tint)

        HStack(spacing: 12) {
          ForEach(run.steps) { step in
            Label(step.name, systemImage: step.status.symbolName)
              .font(.caption)
              .foregroundStyle(step.status.tint)
              .lineLimit(1)
          }
        }
      }

      if let error = run.error, !error.isEmpty {
        Text(error)
          .font(.caption)
          .foregroundStyle(.red)
          .textSelection(.enabled)
      }
    }
    .padding(16)
    .background(.background.secondary, in: RoundedRectangle(cornerRadius: 12))
    .overlay {
      RoundedRectangle(cornerRadius: 12)
        .stroke(.separator.opacity(0.45), lineWidth: 1)
    }
  }
}
