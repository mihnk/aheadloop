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
    how: 'How it works',
    use: 'Use it',
    start: 'Get started',
    docs: 'Docs',
    github: 'GitHub',
    product: 'Product',
    agents: 'Agents',
    evidence: 'Evidence',
    roadmap: 'Roadmap',
    lang: 'Language',
    theme: 'Switch colour theme',
    menu: 'Open menu',
    close: 'Close menu',
    by: 'by mihnk',
  },
  tags: {
    illustrative: 'Illustrative',
    observed: 'Observed with real agents',
    tested: 'Tested',
    fig: 'Fig.',
  },
  footer: {
    project: 'A <a href="https://mihnk.org">mihnk</a> project · Apache-2.0',
    releases: 'Releases',
    security: 'Security',
    pages: 'Pages',
  },

  landing: {
    tag: '0.1.0-alpha.1 · early alpha · Apache-2.0',
    title: 'Continuous verification for coding agents.',
    lede: 'Aheadloop runs your project’s approved checks on snapshots of the workspace while the agent keeps working, reports failures back to it, and answers one question before it finishes: did this exact code pass?',
    install: 'Install 0.1.0-alpha.1',
    github: 'View on GitHub',
    facts: [
      'Self-hosted · macOS and Linux',
      'Claude Code and Codex hooks; other agents through the CLI',
    ],
    video: 'Real recording of Aheadloop with Claude Code, 64 seconds',
    captions: 'English',
    badge: 'Real recording · 64 s · real time',
    chaptersLabel: 'Chapters',
    chapters: [
      ['9', '0:09', 'Checks start in the background'],
      ['23', '0:23', 'A failure reaches the agent'],
      ['41', '0:41', 'The agent runs verify'],
      ['51', '0:51', 'Gate passed on the final content'],
    ],
    fig1: 'Fig. 1 — The published alpha with Claude Code on examples/go-monorepo. Controlled demo: one bug was planted in libs/money before the agent started.',

    problemTag: 'The problem',
    problemTitle: 'The agent says done. Did the code pass?',
    notes: [
      [
        'Checks run too late.',
        'In the classic loop, builds and tests run after commit and push. By then the agent has moved on.',
      ],
      [
        'Results drift from the code.',
        'A result for an earlier edit, or a cached shortcut that skipped verification, can make unverified code look verified.',
      ],
      [
        'Checks can be weakened.',
        'An agent can edit the checks it is judged by. A pass should count only under the policy a developer approved.',
      ],
    ],
    quote:
      'A pass must apply to exactly the code that was verified, under the approved policy, in a known environment.',
    aside:
      'That is the rule Aheadloop enforces. Everything else on this page follows from it: when checks run, what they are bound to, and where they execute.',

    howTag: 'How it works',
    howTitle: 'Verification moves inside the agent’s loop.',
    howLede:
      'The classic loop still runs: commit, push, CI, review. Aheadloop adds an inner loop of change, check and feedback, so the agent hears about a failure before anything leaves the workspace.',
    loop: {
      agent: 'agent',
      commit: 'commit',
      push: 'push',
      ci: 'CI',
      review: 'review',
      merge: 'merge',
      change: 'change',
      feedback: 'feedback',
      exit: 'check · passed exits the inner loop',
    },
    fig2: 'Fig. 2 — Inner loop inside the classic loop. Only a passed check exits it.',
    steps: [
      {
        title: 'Snapshot',
        chip: 'running',
        kind: 'run',
        text: 'Once the agent’s edits settle, the workspace becomes an immutable, content-addressed snapshot, uncommitted files included. The approved checks start in Docker while the agent keeps working.',
        img: 'step1-console.jpg',
        w: 744,
        h: 324,
        cap: 'Real capture from the recording at 0:09 · gate pending, checks in flight',
      },
      {
        title: 'Feedback',
        chip: 'failed',
        kind: 'fail',
        text: 'When a required check fails, the hook reports it to the agent with the file and line, while the agent is still working.',
        img: 'step2-log.jpg',
        w: 960,
        h: 140,
        cap: 'Real capture from the recording at 0:15 · test-money failed on the planted bug',
      },
      {
        title: 'Verify',
        chip: 'reused + re-run',
        kind: '',
        text: 'Before finishing, the agent runs <code>aheadloop verify --session</code>. It blocks until the exact current content is verified. Identical work is shared, and eligible passed results are reused.',
        img: 'step3-log.jpg',
        w: 960,
        h: 140,
        cap: 'Real capture from the recording at 0:35 · test-catalog reused, the rest re-run',
      },
      {
        title: 'Gate',
        chip: 'passed',
        kind: 'ok',
        text: 'When the agent stops, the gate evaluates the required checks for the final snapshot: passed, failed, pending or unknown. It fails closed.',
        img: 'step4-log.jpg',
        w: 960,
        h: 118,
        cap: 'Real capture from the recording at 0:45 · all four required checks passed',
      },
    ],
    idTag: 'What a pass is bound to',
    idTitle: 'A result counts only for the identity it was produced under.',
    idText:
      'Change any part and the earlier result no longer applies. Checks come from the approved revision of <code>aheadloop.json</code>; edits, including an agent’s, take effect only after <code>aheadloop policy diff</code> and <code>aheadloop policy approve</code>.',
    identity: [
      'Project',
      'Policy revision',
      'Resolved check definition',
      'Source content',
      'Upstream checks',
      'Consumed artifacts',
      'Executor profile and image digest',
      'Platform and runtime',
    ],

    useTag: 'Use it in your infrastructure',
    useTitle: 'One engine, from a laptop to a cluster.',
    useLede:
      'The daemon on your machine and the central server run the same verification engine. What changes is where checks are requested and where they execute.',
    mapLabel:
      'Agents and CI send requests to the Aheadloop engine, which runs checks on local Docker, remote workers or Kubernetes Jobs.',
    from: 'Requests come from',
    fromNodes: [
      ['Claude Code', 'hooks'],
      ['Codex', 'hooks'],
      ['Other CLI agents', 'AGENTS.md'],
      ['CI job', 'ci verify'],
    ],
    engine: [
      ['Approved policy', 'policy approve'],
      ['Snapshots and identity', 'content-addressed'],
      ['Scheduling and reuse', 'shared in-flight work'],
      ['Gate', 'fails closed'],
    ],
    engineCap: 'daemon (Unix socket) or central server',
    runOn: 'Checks run on',
    runNodes: [
      ['Local Docker', 'standalone'],
      ['Remote Docker workers', 'mTLS'],
      ['BuildKit', 'image builds'],
      ['Kubernetes Jobs', 'restricted'],
    ],
    fig3: 'Fig. 3 — System map. Illustrative diagram of documented components; see docs/architecture.',
    modes: [
      {
        who: 'Individual developers',
        title: 'Local continuous verification',
        text: 'A daemon on your machine runs checks in local Docker. Install the hooks for your agent and keep working; the console shows every snapshot and gate.',
        code: ['$ aheadloop daemon start', '$ aheadloop integration install claude-code'],
        links: [['Getting started →', 'getting-started.md']],
      },
      {
        who: 'Engineering teams',
        title: 'Shared verification infrastructure',
        text: 'A central server runs the engine for the team. Clients need no Docker; checks run on remote Docker workers over mutual TLS, with organizations, teams, quotas, worker pools and audit history.',
        code: ['# one trusted organization, one server', '# remote workers, fenced assignments'],
        links: [['Distributed deployment →', 'distributed-deployment.md']],
      },
      {
        who: 'Platform teams',
        title: 'Kubernetes and CI',
        text: 'A Helm chart for the server and an executor that runs checks as restricted Jobs, with optional rootless BuildKit and Prometheus metrics. In CI, the exact checked-out commit is verified, reusing development results only where that is provably safe.',
        code: ['$ aheadloop ci verify --project payments'],
        links: [
          ['Kubernetes →', 'kubernetes.md'],
          ['CI →', 'ci.md'],
        ],
      },
    ],

    startTag: 'Get started',
    startTitle: 'Start with one project on your machine.',
    startText:
      'macOS or Linux, Docker, git recommended. No root privileges needed. Windows is not supported.',
    download: 'Download 0.1.0-alpha.1',
    walkthrough: 'Full walkthrough',
    startSteps: [
      [
        'Install a release',
        'Download the archive for your platform and SHA256SUMS, check it, follow INSTALL.md.',
      ],
      [
        'Write and approve the policy',
        '<code>aheadloop init</code> writes aheadloop.json and asks before approving it.',
      ],
      [
        'Connect your agent',
        'Project-local hooks for Claude Code or Codex, or an instructions block for other CLI agents.',
      ],
    ],
    quick: [
      '$ cd your-project',
      '$ aheadloop daemon start',
      '# writes aheadloop.json; asks before approving it',
      '$ aheadloop init',
      '$ aheadloop integration install claude-code',
      '# read-only console at http://127.0.0.1:7420',
      '$ aheadloop ui',
    ],

    limitsTag: 'Status and limits',
    limitsTitle: 'What it does not claim.',
    limitsLink: 'Security assumptions →',
    limits: [
      'Early alpha. Expect incompatible changes between alpha releases.',
      'Standalone mode trusts the local user. Approval prevents silent policy changes, not a deliberate same-user process.',
      'Distributed mode assumes one trusted organization and a single server. A compromised worker could report a result it did not produce. No high availability.',
      'Hostile multi-tenant isolation is not claimed. Containers and Pods share a kernel.',
      'A gate is evidence for one snapshot. It does not replace branch protection, required CI status checks or code review.',
    ],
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

    archTag: 'Architecture',
    archTitle: 'Same engine in every mode. Only the edges change.',
    archNote:
      'Illustrative diagrams of documented components. Sources: README, docs/distributed-deployment.md, docs/kubernetes.md, docs/ci.md.',
    archPanels: {
      standalone: {
        title: 'Standalone',
        who: 'Individual developers',
        zone: 'Developer machine',
        agent: ['Claude Code or Codex', 'hooks after edits and at stop'],
        toDaemon: 'hooks · Unix socket',
        daemon: ['daemon', 'policy · snapshots · gate'],
        runs: 'runs',
        docker: ['Local Docker', 'hardened container per check'],
        serves: 'serves',
        ui: ['aheadloop ui', 'read-only console · 127.0.0.1:7420'],
        notes: [
          'Everything on one machine; the daemon trusts the local user.',
          'Checks run on immutable snapshots, so later edits cannot affect a running check.',
          'Agents must not approve policies; approval is a developer action.',
        ],
      },
      team: {
        title: 'Team server',
        who: 'Engineering teams',
        clients: 'Developer machines',
        client: ['Agent + aheadloop client', 'no Docker needed'],
        mtls: 'mTLS',
        serverZone: 'Server',
        server: ['server', 'same engine · orgs, teams, quotas, pools, audit'],
        fenced: 'fenced, mTLS',
        pools: 'Worker pools',
        worker: 'Docker worker',
        buildkit: 'BuildKit builds',
        notes: [
          'One central server runs the same engine for every client.',
          'Workers are authenticated and fenced; a compromised worker could still report a result it did not produce.',
          'One trusted organization, a single server, no high availability.',
        ],
      },
      kube: {
        title: 'Kubernetes',
        who: 'Platform teams',
        zone: 'Kubernetes cluster · Helm chart deploy/helm/aheadloop',
        server: ['server', 'StatefulSet · one replica · PVC'],
        mtls: 'mTLS',
        executor: ['Kubernetes executor', 'Deployment · Role in execution namespaces only'],
        creates: 'creates',
        jobs: ['Check Jobs', 'aheadloop-exec · Pod Security restricted'],
        buildkit: ['BuildKit Jobs', 'optional · rootless · aheadloop-build'],
        metrics: 'metrics',
        prometheus: ['Prometheus', 'optional metrics'],
        others: ['Docker workers on other hosts', 'can register with the same server'],
        notes: [
          'Checks run as Jobs in a namespace with Pod Security restricted.',
          'Tested on a local three-node kind cluster; managed clusters are not yet tested.',
          'Containers and Pods share a kernel: not hostile multi-tenant isolation.',
        ],
      },
      ci: {
        title: 'CI',
        who: 'Platform teams',
        job: 'CI job',
        checkout: ['git checkout', 'HEAD: commit and full tree'],
        verify: ['aheadloop ci verify --project payments', 'project pinned in CI config'],
        claim: 'commit claim',
        gateZone: 'Server or local daemon',
        gate: ['CI gate', 'snapshot must equal the commit'],
        dev: ['Development results', 'reused only where provably safe'],
        exit: 'exit 0 only if passed',
        pipeline: ['Pipeline', 'exit code · JSON report · Markdown summary'],
        notes: [
          'Verifies the exact checked-out commit under the project’s CI gate.',
          'A checkout naming another project is refused.',
          'A gate is evidence for one snapshot; keep branch protection and required CI checks.',
        ],
      },
    },
    archLegend: [
      'trust or deployment boundary',
      'request or execution path',
      'the one note to read first',
    ],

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
