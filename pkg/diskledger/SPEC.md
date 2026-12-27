# Disk usage measurement

Referenced blocks can survive deletion. Check volume space to measure actual reclaim.

## EARS Requirements

**DL-01** When measuring a path, the system shall report allocated bytes as the sum of st_blocks times 512 over distinct file and directory inodes on the root device, skipping subtrees on other devices.

**DL-02** When a tree contains several links to one inode, the system shall count that inode once within the tree and describe allocated bytes as referenced blocks, since external links and copy-on-write clones may retain those blocks.

**DL-03** The system shall skip symbolic links at the measurement root and within the walk, including a root link supplied with trailing separators or a final dot.

**DL-04** When measuring a path, the system shall report the sum of distinct regular file lengths alongside allocated bytes. A sparse hole contributes to length without requiring allocated blocks.

**DL-05** If a path does not exist, then the system shall report zero usage marked missing rather than an error.

**DL-06** If part of a tree is unreadable, then the system shall return the partial total marked partial. A child that disappears during enumeration shall contribute zero without making the remaining inventory partial. Cancellation between entries shall return the context error and preserve the partial total.

## BDD Traceability

- Feature: `agm/test/bdd/features/observability_package_guardrails.feature`
- Test consequence: The feature checks the package and its cancellation rule. Filesystem tests in `pkg/diskledger/measure_test.go` cover changes during enumeration. `pkg/diskledger/devkey_linux_test.go` checks full-width Linux device identifiers.
