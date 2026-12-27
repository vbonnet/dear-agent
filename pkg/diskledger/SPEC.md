# Disk usage measurement

A tree can reference more blocks than deleting it would free. Compare apparent
lengths and filesystem allocation separately. Measure free space on the volume
to determine whether a cleanup actually returned space.

## EARS Requirements

**DL-01** When measuring a path, the system shall report allocated bytes as the sum of st_blocks times 512 over distinct file and directory inodes on the root device, skipping subtrees on other devices.

**DL-02** When a tree contains several links to one inode, the system shall count that inode once within the tree and describe allocated bytes as referenced blocks, since external links and copy-on-write clones may retain those blocks.

**DL-03** The system shall skip symbolic links at the measurement root and within the walk, including a root link supplied with trailing separators or a final dot.

**DL-04** When measuring a path, the system shall report the sum of distinct regular file lengths alongside allocated bytes. A sparse hole contributes to length without requiring allocated blocks.

**DL-05** If a path does not exist, then the system shall report zero usage marked missing rather than an error.

**DL-06** If part of a tree is unreadable, then the system shall return the partial total marked partial. A child that disappears during enumeration shall contribute zero without making the remaining inventory partial.

## BDD traceability

- No BDD change, with reason: deterministic filesystem tests in `pkg/diskledger/measure_test.go` verify byte counts, aliases and incomplete walks. `pkg/diskledger/devkey_linux_test.go` verifies full-width Linux device identifiers. This slice has no command or workflow.
