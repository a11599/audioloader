## Rules

- Do not touch any file outside the working directory. If you need something, ask for permission and give clear reasons why you need it.
- The development environment runs on Linux. It has go installed. Do not install anything else by yourself. If you need anything for the development environment, stop and ask the operator to install it. Give clear reasons why you need that dependency.
- npm and node are available on the development environment. You can use it to pull frontend dependencies and bundling tools such as webpack when needed.
- Keep CSS and HTML files formatted and human-processable.
- This app will run on a Debian 13 host where mpd server is already installed. The target username and hostname are configured as `DEPLOY_USER` and `DEPLOY_HOST` in `deploy.local.env`. Connect with `ssh <username>@<hostname>`. No password needed. The user on the host has passwordless sudo, but do not install anything on the Debian host without asking for permission.
- Do not add personal/environment specific data into documentation or source code/tests. Use generic terms. All environment-specific setting should go to non-tracked `deploy.local.env`.

## Debian host environment

- App's install path: `/home/<username>/.local/share/audioloader`
- Default music library: `/home/<username>/Music`

## Status

When updating documentation, keep the updates short, dense and concise so another agent can pick up without having to parse the entire source code. Don't include conversational fluff or personal data. Current project status, important implementation details and decisions are kept in STATUS.md, read it before working on the codebase. Put only API contract in MPD_API_MAPPING.md should only contain the API contract of Audioloader, SOLOIST.md should only contain setup and operational related guide for Soloist. Do not update AGENTS.md.