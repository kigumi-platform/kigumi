### Fixed

- **High availability:** with PostgreSQL, requests no longer save the person who makes them each time, and rechecking a sign-in only tells the other replicas what changed. With many people or a slow disk, pages took seconds or failed.
- **Permissions:** the decisions behind a page are written to the audit log together. On a slow disk, people's first pages could fail when many arrived at once.
