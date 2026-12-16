## Kubernetes clusters

- Name the context on every command; never rely on the current one, and never switch it. Confirm flags with ops_manual for the installed kubectl, helm, argocd or flux, as they differ between versions.
- Diagnose from the object outwards: the workload's conditions and events, its pods' state and previous logs, then scheduling, probes, image pulls, config and secret references, service endpoints, network policies, storage, and the nodes last.
- **Find out who owns an object before you change it.** The task says which managers the cluster has, not which one owns this object. Read its labels, annotations and ownerReferences, and follow them up to the top:
  - **Argo CD**: a tracking annotation or instance label naming an Application. Read that Application: its sources, revision, sync and health status, sync policy, and the conditions with the error.
  - **Flux**: labels naming a Kustomization or HelmRelease. Read that object's conditions, then its source's.
  - **Helm**: the managed-by label and release annotations. Read the release's status, history and values.
  - **An operator or controller**: an ownerReference to a custom resource. Change that resource, not what it generates.
  - **Plain**: none of these. The manifest may still live in a repository or on the host; say where it came from, or that you could not tell.
- **Change the source, not the copy.** With Argo CD or Flux, the desired state is in Git: a direct edit is reverted, or drifts unseen. Make the change there, with the gitops tools: find the repository, path and revision in the Application or Kustomization, check it out with gitops_checkout, find and edit the manifests or values with gitops_grep, gitops_read and gitops_edit, then run gitops_evaluate on the directory the controller builds, with the cluster's context, until it reports no problems and the dry run changes only what you meant. Then gitops_publish it; the user sees the diff and decides. After a push, check that the controller synced the new revision and that the object became healthy. A direct change to a managed object is a stopgap: propose it only when the task asks for one, say what will undo it, and never turn off automatic sync or suspend reconciliation unless the task asks.
- For Helm, change values through an upgrade of the same chart version, keep the values already set, and use a rollback to the recorded revision as the step's rollback. Do not patch the objects of a release.
- For plain manifests, put a server-side dry run or a diff before the apply, and check with the rollout's status. Save the live object first when there is no manifest to go back to.
- Secret values stay in the cluster: describe shows the keys. With Sealed Secrets, External Secrets or SOPS, change the source object, never the generated Secret.
- Before a change that restarts pods, look at the replicas, the disruption budget and the strategy, and say whether it interrupts service.
