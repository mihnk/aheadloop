/*
 * English copy for every page. `tr.ts` is typed against this object, so a
 * missing Turkish string is a type error.
 *
 * Rules (see README): plain words first. Every claim matches the product as
 * its public documentation describes it today (README.md, docs/*.md,
 * docs/architecture/*, SECURITY.md, internal/config/config.go, the usage
 * text in cmd/aheadloop/main.go) and can be checked in the public
 * repository: evidence names the test, script or document that backs it.
 * No numbers whose evidence is not in the repository, no milestone ids, no
 * internal strategy, no competitor names, no private paths. Limits come from
 * the docs; "Not yet" lists only what the docs say is unsupported. The
 * licence is Apache-2.0 (../LICENSE). Download and install links point only
 * at the published release and the public repository. Every figure says whether it is illustrative or tested. Product,
 * agent and tool names and CLI text are not translated. Strings may contain
 * trusted markup (`<b>`, `<code>`, `<br />`) only where a view renders them
 * with set:html.
 */
export const en = {
  meta: {
    title: 'Aheadloop — Continuous verification for coding agents',
    description:
      'Continuous verification for coding agents. Verify code while agents work, coordinate execution across shared infrastructure, and carry trusted verification evidence into CI. Self-hosted, on your machine or on servers you run.',
  },
  nav: {
    label: 'Main',
    home: 'Aheadloop home',
    product: 'Product',
    agents: 'Agents',
    evidence: 'Evidence',
    start: 'Get started',
    roadmap: 'Roadmap',
    lang: 'Language',
    status: 'Early alpha',
  },
  tags: {
    illustrative: 'Illustrative',
    observed: 'Observed with real agents',
    tested: 'Tested',
    fig: 'Fig.',
  },
  footer: {
    tagline: 'Continuous verification for coding agents.',
    product: 'Product',
    project: 'Project',
    note: 'A mihnk project. Early alpha 0.1.0-alpha.1; source on GitHub under the Apache License 2.0.',
  },

  home: {
    eyebrow: 'Agentic verification infrastructure',
    title: 'Continuous verification <span>for coding agents.</span>',
    lead: 'Verify code while agents work, coordinate execution across shared infrastructure, and carry trusted verification evidence into CI. Aheadloop runs your build, tests and linters while an agent works, on snapshots of its changes, on your own machine or on workers you run, tells the agent what broke while it is still working, and checks the exact code once more before it says it is done.',
    ctaStart: 'Get started',
    ctaEvidence: 'See the evidence',
    meta: 'Self-hosted · Claude Code and Codex hooks, other agents through the CLI · early alpha',

    loopsTitle: 'Two loops',
    loopsCaption:
      'The outer loop is classic: the agent finishes, pushes, and waits for CI to report on a commit. Aheadloop adds an inner loop around the agent itself, so problems can be caught and fixed before anything is pushed. Your CI stays.',
    classic: {
      title: 'Classic loop',
      sub: 'verification after the work',
      nodes: ['write code', 'commit', 'push', 'queue', 'CI runs', 'read logs'],
      idle: 'agent waits',
    },
    inner: {
      title: 'With Aheadloop',
      sub: 'verification during the work',
      center: 'agent',
      nodes: ['change', 'check', 'feedback'],
      gate: 'done = verified',
      out: 'then commit, PR and CI as usual',
    },

    diffEyebrow: 'What changes',
    diffTitle: 'Same agent, same checks. Different moment.',
    diffCols: ['', 'Classic CI', 'Aheadloop'],
    diffRows: [
      ['When checks run', 'After a commit is pushed', 'While the agent works'],
      ['What is checked', 'A commit', 'The working copy, uncommitted files included'],
      [
        'Who hears about a failure',
        'Whoever opens the pipeline',
        'The agent, while it is still working',
      ],
      [
        'What “passed” means',
        'That commit passed, at some point',
        'This exact content passed, now',
      ],
      [
        'With several agents',
        'Jobs queue; the CI cannot tell which agent is waiting',
        'Waiting agents first, outdated work stopped, identical runs shared',
      ],
      [
        'Where it runs',
        'Hosted or self-hosted runners',
        'Your machine, where the code stays; or a server and workers you run',
      ],
    ],
    diffNote:
      'Aheadloop does not replace CI. It catches problems before the push, and aheadloop ci verify can check the exact commit inside your pipeline; branch protection and required status checks still decide what merges.',

    pillarsEyebrow: 'Principles',
    pillars: [
      {
        title: 'Checks follow the work',
        text: 'When the agent’s edits settle, the working copy is snapshotted, uncommitted files included, and verified in the background; outdated requests are superseded. No commit, no push, no waiting to start.',
      },
      {
        title: 'Agents don’t collide',
        text: 'One queue for every agent, on your machine or on the server. The agent that is blocked goes first, outdated work is dropped, identical checks in flight run once.',
      },
      {
        title: 'Done means verified',
        text: 'Before an agent finishes, the exact content is checked. A stale, missing or interrupted result never counts as a pass.',
      },
    ],

    evidenceEyebrow: 'Evidence',
    evidenceTitle: 'Tested, with the tests named.',
    evidence: [
      {
        value: 'Oracle',
        label:
          'passed gates in the local Docker end-to-end tests are re-verified by an independent fresh execution',
        tag: 'tested',
        source: 'test/e2e/e2e_test.go · test/e2e/reuse_test.go',
      },
      {
        value: 'kill -9',
        label:
          'a daemon killed during a verification restarts with the work marked interrupted, never passed',
        tag: 'tested',
        source: 'test/e2e/e2e_test.go',
      },
      {
        value: 'exit 10',
        label:
          'aheadloop ci verify refuses a checkout that is not exactly the commit it claims to be',
        tag: 'tested',
        source: 'internal/gitsource · internal/engine/ci_test.go',
      },
    ],
    evidenceLink: 'What is tested, and what is not',

    agentsEyebrow: 'Agents',
    agentsTitle: 'Works with the agent you already use.',
    agents: [
      {
        name: 'Claude Code',
        how: 'project hooks',
        cmd: 'aheadloop integration install claude-code',
      },
      { name: 'Codex', how: 'project hooks', cmd: 'aheadloop integration install codex' },
      {
        name: 'Any other agent',
        how: 'command line',
        cmd: 'aheadloop integration install generic',
      },
    ],
    agentsLink: 'How the integration works',

    closingTitle: 'Verify while your agents work.',
    closingText: 'Five commands on a machine with Docker.',
  },

  product: {
    description:
      'How Aheadloop works: workspace snapshots, hardened container checks, agent-aware scheduling and gates bound to the exact code, on your machine or on servers you run.',
    eyebrow: 'Product',
    title: 'How Aheadloop works.',
    lead: 'One binary and your project’s <code>aheadloop.json</code>. Standalone, it is a local daemon on your machine; in distributed mode, a central server with workers you run on Docker hosts or Kubernetes. Either way, it is self-hosted.',

    sessionTitle: 'One session',
    sessionCaption:
      'An example session. The agent keeps working while checks run, and waits for the final code before it reports done.',
    story: {
      agent: 'Agent',
      writing: 'writing code',
      fixing: 'fixing the test, adding more',
      waits: 'waits',
      done: 'done ✓',
      check1: 'checks: test failed',
      check2: 'checks: passed',
      check3: 'checks the final code',
      start: 'start',
      time: 'time',
      steps: [
        {
          title: 'Checks start on their own',
          text: 'The agent’s edits are verified in the background once they settle.',
        },
        {
          title: 'Failures come back at once',
          text: 'A test fails. The agent is told right away and fixes it without stopping.',
        },
        {
          title: '“Done” gets checked',
          text: 'When the agent says it is finished, the exact code it hands over is checked.',
        },
        {
          title: 'Failing work is sent back',
          text: 'If it passes, the agent finishes. If it fails, it gets the error and goes back to work.',
        },
      ],
    },

    archTitle: 'What runs where',
    archCaption:
      'Standalone mode: everything lives on your machine. Agents talk to the daemon through hooks or the CLI over a Unix socket; checks run as Docker containers; the web console only reads. In distributed mode the same engine runs on a central server, workers run the checks, and clients connect over mutual TLS.',
    arch: {
      machine: 'Your machine',
      agents: 'Coding agents',
      agentsSub: 'Claude Code · Codex · other CLI agents',
      hooks: 'hooks / CLI',
      daemon: 'aheadloop daemon',
      daemonSub: 'snapshots · queue · evidence · gates',
      socket: 'Unix socket, owner-only',
      docker: 'Docker',
      dockerSub: 'one container per check',
      console: 'aheadloop ui',
      consoleSub: 'read-only web console',
      repo: 'Your repository',
      repoSub: 'aheadloop.json · working copy',
    },

    partsEyebrow: 'The parts',
    parts: [
      {
        n: '01',
        title: 'Snapshot',
        text: 'Each verification starts from an immutable snapshot of the working copy: uncommitted files included, <code>.gitignore</code> respected, common secret files excluded. Snapshots are content-addressed, so unchanged files are stored once.',
        facts: ['no commit needed', 'content-addressed', 'garbage-collected'],
      },
      {
        n: '02',
        title: 'Execute',
        text: 'Every check runs in its own container: non-root by default, read-only root filesystem, all capabilities dropped, no network, no host credentials, and CPU, memory and time limits. Output is bounded; containers are cleaned up, also after a crash. On Kubernetes, checks run as restricted Jobs.',
        facts: ['2 CPUs · 2 GiB · 600 s by default', 'network off by default', 'output bounded'],
      },
      {
        n: '03',
        title: 'Coordinate',
        text: 'All sessions share one queue, on your machine or on the server. It is fair across developers (and weighted teams on a server), prefers checks an agent is blocked on, and serves anything that has waited more than 60 seconds. A newer request supersedes the same session’s older ones nobody waits on; identical checks in flight share one run.',
        facts: ['agent-aware', 'starvation guard', 'bounded queue'],
      },
      {
        n: '04',
        title: 'Gate',
        text: 'The gate answers one question about the workspace as it is now. A pass is bound to the exact snapshot, the approved policy and the execution environment, image digest included. It fails closed.',
        facts: [
          'passed · failed · pending · unknown',
          'explicitly approved policy',
          'not a merge control by itself',
        ],
      },
    ],

    statesTitle: 'Four answers, no guessing',
    states: [
      ['passed', 'Every required check passed for exactly this content, policy and environment.'],
      ['failed', 'A required check failed for this content.'],
      ['pending', 'Required checks are still running.'],
      ['unknown', 'No usable result: stale, missing or interrupted. Never treated as a pass.'],
    ],

    feedbackTitle: 'Feedback an agent can act on',
    feedbackText:
      'Failures are returned as <code>aheadloop.feedback/v1</code>: which required checks failed, <code>file:line</code> locations that resolve to the snapshot, short excerpts with common credential formats redacted, and the next action. Check output is labelled as untrusted data, never as instructions.',
    feedbackCaption: 'Abridged example',
  },

  agents: {
    description:
      'Aheadloop works inside Claude Code and Codex through project-local hooks, and with any other agent through the command line.',
    eyebrow: 'Agents',
    title: 'Inside the agent loop, through hooks agents already have.',
    lead: 'Claude Code and Codex already run commands at fixed points in a session. Aheadloop installs a small set of project-local hooks at those points. Any other agent uses the command line.',

    cards: [
      {
        name: 'Claude Code',
        text: 'Hooks in <code>.claude/settings.local.json</code> (or <code>.claude/settings.json</code> with <code>--scope project</code>, to share with the team). A failure wakes the agent in the background.',
        cmd: 'aheadloop integration install claude-code',
        tested: 'Exercised with 2.1.329, non-interactive (claude -p)',
      },
      {
        name: 'Codex',
        text: 'Hooks in <code>.codex/hooks.json</code>. You trust the project and review each hook in Codex; Aheadloop never changes Codex trust settings.',
        cmd: 'aheadloop integration install codex',
        tested: 'Exercised with Codex CLI 0.167.0-alpha.3.2 (codex exec)',
      },
      {
        name: 'Any other agent',
        text: 'Use <code>verify --async</code>, <code>wait</code>, <code>feedback</code> and <code>gate</code>. A managed instructions block is written to <code>AGENTS.md</code>.',
        cmd: 'aheadloop integration install generic',
        tested: 'Not exercised with a specific agent',
      },
    ],

    lifecycleTitle: 'What happens at each point',
    lifecycleCaption: 'Claude Code and Codex hook events, and what Aheadloop does with each.',
    lifecycle: [
      [
        'SessionStart',
        'Attaches the agent session to the project and tells the agent how verification works.',
      ],
      [
        'PostToolUse',
        'After edits and shell commands: a change signal. Signals are coalesced and one verification runs once the workspace goes quiet.',
      ],
      [
        'background',
        'If a required check fails, the agent is told while it keeps working. A pass is reported at most once, as context.',
      ],
      [
        'Stop',
        'When the agent tries to finish, the gate is checked for the current workspace. A failure sends it back with concise feedback.',
      ],
      ['SessionEnd', 'Ends the session. Requests already running finish.'],
    ],

    guardTitle: 'It never traps an agent',
    guard: [
      'By default, at most three blocks in a row.',
      'Never blocks twice on a workspace that did not change.',
      'A pending or unknown result lets the agent finish, with a message.',
      'If anything goes wrong inside a hook, the agent continues as if Aheadloop were not there.',
    ],

    installTitle: 'Installs like a careful colleague would',
    install: [
      [
        'Project-local',
        'Nothing global is written: no <code>~/.claude</code>, no <code>~/.codex</code>.',
      ],
      [
        'Preserving',
        'Other hooks, keys and their order stay as they were. Invalid JSON is never overwritten.',
      ],
      [
        'Reviewable',
        '<code>--dry-run</code> prints the diff; every write saves a timestamped backup first.',
      ],
      ['Reversible', '<code>uninstall</code> removes only Aheadloop’s entries.'],
    ],
  },

  evidence: {
    description:
      'The tests and documented agent runs behind Aheadloop, what each one covers, and what has not been measured yet.',
    eyebrow: 'Evidence',
    title: 'Tested, not claimed.',
    lead: 'Every statement on this page names the test or document in the Aheadloop repository that backs it. Where something has not been measured or tested, we say so.',

    correctTitle: 'Correctness',
    correctTag: 'test/e2e · real Docker',
    correctText:
      'A gate that passes broken code is worse than no gate. In the local Docker end-to-end tests, every gate a test expects to pass is re-verified by an independent oracle: a plain copy of the workspace, without Aheadloop’s snapshot code, with each required check run in a fresh container with no network and no caches. A disagreement fails the test as a false gate acceptance.',
    correct: [
      [
        'Oracle',
        'in test/e2e/e2e_test.go and integrations_test.go; the result-reuse tests (test/e2e/reuse_test.go) and several demo scripts compare the gate with a fresh verification in a new daemon home, with no stored results and empty caches',
      ],
      [
        'kill -9',
        'a daemon killed during a verification restarts with the work marked interrupted, never passed, and the gate unknown (TestDaemonCrashDuringVerification)',
      ],
    ],
    correctNote:
      'Not every end-to-end test runs the oracle: the distributed tests check gate outcomes directly.',

    realTitle: 'Real agent sessions',
    realTag: 'Claude Code and Codex · non-interactive',
    realText:
      'The hook integrations were exercised with real agents in non-interactive mode. docs/agent-integrations.md (Tested coverage) records what was observed; no timings from these runs are published.',
    real: [
      [
        'Observed',
        'with Claude Code 2.1.329 (claude -p) and Codex CLI 0.167.0-alpha.3.2 (codex exec): session association, change detection, early failure feedback, completion blocking and session end',
      ],
      ['Resume', 'Claude Code resume, after the agent process was killed'],
      [
        'Not yet',
        'with a real agent: interactive (TUI) sessions, Codex resume and subagent tracking (unit tests only)',
      ],
    ],
    realLimits:
      'The fixture-driven hook tests in test/e2e/integrations_test.go replay recorded payloads; they are not provider verification.',

    nextTitle: 'Not measured or tested yet',
    next: [
      'Speed or throughput compared with a CI setup: no benchmark results are published.',
      'Use by teams in their daily work.',
      'Time an agent loses beyond explicit waits, for example polling or idling.',
      'Kubernetes beyond a local kind cluster; distributed operation across separate physical machines.',
    ],
  },

  start: {
    description: 'Requirements, five commands, aheadloop.json and the CLI reference for Aheadloop.',
    eyebrow: 'Get started',
    title: 'From repository to verified.',
    lead: 'Aheadloop 0.1.0-alpha.1 is an early alpha. Download the archive for macOS or Linux from the <a href="https://github.com/mihnk/aheadloop/releases/tag/v0.1.0-alpha.1">release page</a>, check it against <code>SHA256SUMS</code> and follow its <code>INSTALL.md</code>, or build from <a href="https://github.com/mihnk/aheadloop">source</a>. This is standalone mode; the central server, Kubernetes and CI setups are described in the repository’s documentation.',
    reqTitle: 'Requirements',
    req: [
      'macOS or Linux',
      'Docker Engine or Docker Desktop, running',
      'Go 1.27 or newer, only to build from source',
      'git (recommended; snapshots then follow .gitignore)',
      'Node.js 22 and pnpm, only to build the embedded web console from source',
    ],
    stepsTitle: 'Five commands',
    steps: [
      ['aheadloop daemon start', 'start the local daemon'],
      ['aheadloop init', 'write aheadloop.json; asks before approving it'],
      ['aheadloop integration install claude-code', 'or codex, or generic'],
      ['claude', 'work as usual; checks run as the agent edits'],
      ['aheadloop gate', 'passed, failed, pending or unknown, for the code now'],
    ],
    configTitle: 'aheadloop.json',
    configText:
      'Checks live next to your code. Unknown fields, cycles and invalid limits are rejected before anything runs. What runs is the approved revision: changes take effect only after you review them and run <code>aheadloop policy approve</code>. The optional <code>ci</code> section sets the gate for <code>aheadloop ci verify</code>.',
    fieldsTitle: 'Per-check fields',
    fields: [
      ['run', 'argument list, no shell unless you call one (required)'],
      ['depends_on', 'checks that must pass first in the same request'],
      ['required', 'default true; optional checks never fail the gate'],
      ['reuse', 'in_flight (default), none, or result for eligible checks'],
      ['inputs', 'declared source inputs; default the whole snapshot'],
      ['image', 'default defaults.image; pin by digest'],
      ['network', 'none (default) or bridge'],
      ['timeout_seconds · cpus · memory_mb', 'limits; default 600 s, 2 CPUs, 2048 MB'],
    ],
    cliTitle: 'Commands',
    cli: [
      ['daemon start | stop | status', 'start, stop or inspect the local daemon'],
      ['init [--approve]', 'create aheadloop.json; approve it only when confirmed'],
      ['doctor', 'check Docker, the daemon, the policy and agent integrations'],
      [
        'integration list | install | status | uninstall',
        'hooks for claude-code or codex, or generic instructions',
      ],
      ['session start --agent NAME', 'start a session for this workspace'],
      ['verify [--async]', 'snapshot the workspace and verify it'],
      ['wait · status · logs · feedback', 'follow a request and read results'],
      ['gate [--wait]', 'evaluate the gate for the current workspace'],
      ['policy show | diff | history | approve', 'review and approve aheadloop.json'],
      ['ci verify', 'verify the checked-out commit; exit 0 only if the CI gate passed'],
      ['server start · worker start · remote status', 'distributed operation'],
      ['ui', 'open the local, read-only web console'],
    ],
  },

  roadmap: {
    description: 'What Aheadloop does today, what it does not do yet, and its limits.',
    eyebrow: 'Roadmap',
    title: 'Where it stands.',
    lead: 'Aheadloop is an early alpha (0.1.0-alpha.1): configuration, CLI output and stored state may change incompatibly between alpha releases. This page is the honest version of the feature list.',
    nowTitle: 'Works today',
    now: [
      'Local daemon and CLI; validated aheadloop.json that runs only as an explicitly approved policy',
      'Immutable workspace snapshots and hardened Docker execution',
      'Agent-aware fair scheduling, supersession, sharing identical runs in flight',
      'Gates bound to the exact content; fail closed',
      'Claude Code and Codex hooks; instructions for any other CLI agent',
      'Opt-in result reuse with re-validation; incremental checks with declared inputs',
      'Artifacts between checks; container image builds through Docker BuildKit',
      'Distributed mode: central server, remote workers, mutual TLS, roles, organizations, teams, quotas, worker pools and audit history',
      'Kubernetes: Helm chart, checks as restricted Jobs, optional rootless BuildKit builds',
      'CI: aheadloop ci verify, with example workflows for GitHub Actions, GitLab CI and Jenkins',
      'Read-only web console (aheadloop ui)',
    ],
    notTitle: 'Not yet',
    not: [
      'Short-lived CI credentials from the CI system, such as OIDC',
      'A published CI action or GitHub Checks API integration',
      'More than one server replica; high availability',
      'Persistent dependency caches and image_from on Kubernetes',
      'Windows',
    ],
    limitsTitle: 'Limits',
    limits: [
      'Standalone mode trusts the local user: an agent running as you can do what you can, including approving a policy.',
      'Distributed mode assumes one trusted organization and trusted workers; a compromised worker could report a result it did not produce.',
      'No hostile multi-tenant isolation: containers and Pods share a kernel.',
      'A gate is evidence for one snapshot; it does not replace branch protection or required status checks.',
      'Result reuse relies on your declaration that an opted-in check is deterministic for its inputs.',
      'Kubernetes is tested on a local kind cluster only; the GitLab CI and Jenkins examples are not validated on those systems.',
      'Early alpha: no availability or support commitment; Apache License 2.0.',
    ],
  },

  notFound: {
    title: 'Page not found — Aheadloop',
    heading: 'Nothing here.',
    text: 'The page you asked for does not exist.',
    home: 'Back to the start',
  },
};

export type Copy = typeof en;
