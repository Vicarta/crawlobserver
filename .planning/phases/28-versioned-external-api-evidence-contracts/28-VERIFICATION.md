# Phase 28 verification

- Read-only v1 projections for published Current Snapshot, Quality, and finalized PageRank evidence.
- Verified own-project read and denied foreign project/session and anonymous reads, including an installation without configured authentication. Unversioned routes are unchanged.
- Missing or inconsistent publication does not initialize, repair, or import records. Existing authentication bookkeeping is unchanged.
- OpenAPI 3.1 and fixture tests cover ready/not-ready and authorization failures; v1 freezes the PageRank algorithm contract.
- Production rollout and authenticated acceptance are pending safe SSH access. Do not mark the phase deployed based on the local contract tests.
