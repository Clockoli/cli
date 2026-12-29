# Attribution generalization and benchmark integrity

- Never hardcode company names, organization names, repository names, repository prefixes, usernames, product names, customer names, task identities, issue numbers, session identifiers or historical user instructions into matching logic.
- Never introduce matching rules specifically designed to recover a known benchmark relationship.
- Never introduce special-case behavior for Manticore, Clockoli or any other particular organization or product.
- Never use benchmark answers, expected task assignments or gold labels during candidate generation, ranking, inference preparation, attribution or resource accounting.
- Never introduce benchmark-specific scoring bonuses, thresholds, aliases, date ranges or exceptions.
- Never encode known historical relationships indirectly through hashes, lookup tables, generated constants, regular expressions or combinations of conditions.
- Never modify evaluation labels to improve measured accuracy.
- Never weaken privacy or authorization requirements to improve benchmark results.
- Never use real benchmark failures as hardcoded production examples in semantic prompts.
- Never assume a specific user language, writing style or communication pattern as proof of task ownership.
- Matching behavior must generalize to arbitrary organizations and previously unseen projects.
- Every matching improvement must have a general technical justification independent of the historical examples that motivated it.
- New matching heuristics must include representative positive and negative tests using unrelated fictional organizations and repositories.
- Structural renaming of organizations, repositories and task identities must not create privileged matching behavior.
- Historical benchmarks must remain evaluation inputs only.
- When removing an existing hardcoded rule causes an accuracy regression, report that regression honestly before attempting a generalized solution.

The following are legitimate when used for their stated purposes and never as hidden matching signals.

- Native agent protocol identifiers.
- Standard file formats.
- Product branding.
- Go import paths.
- Explicit user configuration.
- Dynamically discovered repository identities.
- Generic linguistic processing.
- Isolated test fixtures that cannot influence production behavior.

These rules must apply to all future development sessions, experiments, production implementations and evaluation harnesses.
