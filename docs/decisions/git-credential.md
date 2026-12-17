# The repository's credential, and `git_fetch` and `git_push`

**Written 2026-11-13. The
first of the four ways of `docs/design.md` §6: a credential in a file on the machine
that only the daemon reads. The shape was accepted and asked for six additions, each
a way the credential or the push could still go astray; they are in §4 and §2, and each
has its attempt in §7. What this page says is built, against a made-up credential and a
git server of the tests' own. No real credential is placed on any machine, and none is
asked of any account, without the maintainer's word.**

**Since 2026-12-15 a call may bring the credential itself** (`git.caller_credential`:
`docs/decisions/2026-12-15-decision-caller-credential.md`). It is a fourth source beside the
file, the named secret and the keychain, and uses the pipe of §4 as they do.

Until now no credential has been on the machine at all. This page says what changes
when one is: where it lives, what can read it, how it reaches git, what `git_push` may
do with it, and how each claim is proved by trying.

## 1. What the owner writes

```yaml
git:
  remote: https://github.com/<owner>/<repository>.git   # the one remote the gated tools talk to
  credential_file: /etc/workspace/git-credential        # optional; without it, fetch only, and only what needs none
  push: branch                                          # branch, or none (the default)
```

- **`remote` is named in the configuration, not read from the repository.** The gated
  tools give git this URL themselves. They never use `origin` or any remote of the
  repository's own configuration, so a remote that a command or a person changed in the
  repository cannot become where the credential is sent.
- **`remote` is `https://`, with no user in it, and the configuration takes nothing
  else.** Not `http://`, not SSH, not `git://`, not a path. A token sent over plain HTTP
  can be read on the way. The tests talk to a server of their own over plain HTTP on
  loopback; that is switched on by an argument in the test's own build of the engine
  (`engine.Remote.Loopback`, which the daemon sets from nothing an owner writes, and
  only a test of the daemon's package can reach), never by a configuration key.
- **With `remote` and no `credential_file`**, `git_fetch` is listed and fetches what the
  remote gives without a credential (a public repository). `git_push` is not listed.
- **`push: branch` needs a `credential_file`**, and a `credential_file` needs a
  `remote`. Each is a fault of the configuration otherwise.
- **With no `remote`**, neither tool is listed, as before.

## 2. Where the credential lives, and what can read it

- **A file apart from the workspace and from the daemon's data**, named by the
  configuration. The daemon does not create it and never writes it: the owner does, or a
  job of the owner's that refreshes it. A file inside the workspace or inside the data
  directory is a fault of the configuration.
- **Its owner and mode are checked at every start and at every use, and the daemon does
  not start when they are wrong** (a refusal that says what is wrong and the command
  that puts it right). It must be a regular file, not a link; owned by the daemon's user
  or by root; with no access for others; not writable or runnable by its group;
  group-readable only where the group is the daemon's own; and in a directory that
  nobody but the daemon's user or root can write, since whoever can write the directory
  can put another file in its place. So `0600 workspace` or `0640 root:workspace`, and
  nothing looser. A start that is refused for this is loud on purpose: listing no gated
  tool would hide a misconfigured secret from the one person who must see it.
- **The group.** `0640 root:workspace` lets the daemon's group read the file. That is
  sound because no command runs with the daemon's group outside the confinement: a
  command is a child of the daemon under bubblewrap or Seatbelt, where the file is not
  readable whatever its mode says, and the daemon starts nothing else. A second service
  on the machine put into the daemon's group would read the file; the group is the
  daemon's alone.
- **It is refused with `sandbox: none`.** With no confinement a command runs as the
  daemon's user and can read whatever the daemon can; there is then nothing to keep a
  credential from a command, and the configuration is not valid. A credential needs a
  confinement.
- **No command reads it.** The file is given to the engine as one no command reads, as
  the configuration is. The start's proof has an attempt, "read the repository's
  credential", made first outside the confinement, where it must succeed. (A command
  can see that a file of that name is there. It cannot read it.)
- **The daemon reads it at its start, to see that it is a credential, and then when git
  asks for one, and keeps nothing of it.** At the start it looks at the file's shape
  (§3) and lets go of what it read. After that the file is read once for each operation
  in which the remote asks for a credential, at the moment git asks, so a credential
  that is refreshed on disk is the one used next. Between two operations the daemon's
  memory holds no credential, and an operation the remote answers without asking never
  reads the file at all.

## 3. Which forms it takes

One line: a token, or `user:token`. A bare token is sent as the password with the user
`x-access-token`. (That is what GitHub documents for an installation token, and GitHub
takes a personal access token as the password with any user. Neither has been tried
against GitHub itself from this daemon: no real credential has been used yet, and the
first one will show it.)

| Form | Taken | Why |
|---|---|---|
| **A fine-grained personal access token for the one repository** (`github_pat_…`), with an expiry | yes, and **it is the form this page recommends** (the maintainer's decision, 2026-11-13): a few minutes to make, one repository, one permission, and it ends on a date | the easy path that is still narrow. It is the owner's own token, so it can do in that repository what he can within the permission given, and it lasts until its expiry |
| A GitHub App installation token for the one repository (`ghs_…`), refreshed by the owner's job before it expires | yes, for whoever wants narrower: an hour's life, and the app's permissions, not a person's | the narrowest thing GitHub offers, at the cost of making an app and a job that refreshes the file. Too much to ask of every user as the first step |
| A classic personal access token (`ghp_…`) | yes, **with a warning in the log at every start** that says it reaches every repository its account can and does not expire by itself | the daemon cannot see a token's reach without calling GitHub, which it does not do; it can see this prefix, and says what it means. Refusing it would only teach an owner to rename the problem |
| Anything else on one line | yes, as an opaque token | other forges |
| An SSH private key | **no, not yet**: the daemon does not start, saying so | it needs a key file for git, a known-hosts decision, and a different proof; it is its own piece of work |
| An empty file, or more than one line | no: the daemon does not start | it is not a credential |

The daemon makes no call to any forge to check a token. Whether it is narrow is the
owner's to know.

**Setting up the recommended form**, in five steps (`docs/install.md` §6a has the same):

1. On GitHub: Settings, Developer settings, Personal access tokens, Fine-grained
   tokens, Generate new token. (For a repository an organisation owns, choose the
   organisation as the resource owner; it may have to allow or approve such tokens.)
2. Two settings. **Repository access:** "Only select repositories", and the one
   repository. **Permissions:** under Repository permissions, Contents: Read and write.
   Nothing else; GitHub adds Metadata: Read-only by itself. And set an **expiration**.
3. On the machine, as root, put the token in its file without it passing through a
   command line or a shell's history: `install -m 0600 -o workspace -g workspace
   /dev/stdin /etc/workspace/git-credential`, paste the token, press Enter, then
   Ctrl-D.
4. In `/etc/workspace/workspace.yaml`: `git:` with `remote` (the repository's `https`
   URL, no user in it), `credential_file: /etc/workspace/git-credential`, and
   `push: branch` if the workspace may push.
5. `systemctl restart workspace`, and read its log: a file that is wrong stops the
   start and says the command that puts it right. When the token nears its expiry,
   make a new one and repeat step 3; the daemon reads the file at each use and needs
   no restart.

## 4. How it reaches git

What must not happen: the credential in git's arguments (any user can read a process
list), in an environment a command can read, in the repository's git configuration, in
a URL, in a file the daemon writes, in the record of calls, or anywhere a program that
git starts could pick it up.

- **Down a pipe, to git's credential helper, and only when the helper asks.** The
  daemon starts git with two extra file descriptors: one the helper asks on, one the
  answer comes back on. Git is given, for this one invocation and on its command line, a
  credential helper **scoped to the configured remote's URL** and no other helper. When
  git needs a credential for that URL it runs the helper, which writes `get` on the one
  descriptor and copies what comes back on the other. The daemon reads the file and
  writes `username=…` and `password=…` only then. **Until something asks, both pipes
  are empty**: a git that the remote never asks for a credential carries none, and a
  program that inherited the descriptors and merely reads them reads nothing. The
  helper's text is on the command line; the credential is not.
- **Once.** One asking is answered. The answer's pipe is then closed, so a second asking
  reads nothing. If the remote refuses the credential git does not get it a second time,
  and the operation fails; it does not loop.
- **A program git starts could ask as the helper does.** The descriptors are inherited
  by whatever git runs, and anything holding them can write `get`. So a gated git must
  run no program of the repository's choosing. That is held three ways:
  1. **Hooks do not run.** Every git the engine runs is given an empty hooks directory
     on its command line, which overrides both the repository's `hooks` directory and a
     `core.hooksPath` in its configuration; the file-system monitor and the pager are
     off the same way, a push is never signed, and a fetch starts no maintenance.
  2. **The repository's own configuration is looked at before anything is sent, and a
     key that could steer the operation stops it.** See the list below.
  3. **No command can write the repository's configuration or its hooks.** `.git` is on
     the engine's protected list whole, and the confinement holds the list for every
     command: under a confinement a command cannot write anything under `.git`. (That
     has a cost of its own, which this row found: see §9.) The start's proof has an
     attempt for it, on each file git keeps the configuration in. **No gated operation
     runs on a repository the daemon made no such proof about**: before every fetch and
     push the daemon asks git where the configuration is now, and a file the start did
     not try (the repository was placed after the start, or gained a worktree's
     configuration since) is tried then, as at a start, first outside the confinement
     and then inside, with the outcome a line of the log. If a command could write it,
     nothing is sent and the caller is told to have the maintainer read the log.
- **The keys that stop a gated operation.** Git runs in the repository and reads its
  configuration. Before a fetch or a push the engine lists what the repository's own
  configuration sets (its `config`, a worktree's own, and what they include; the
  system's and the user's are never read by a git the engine runs) and refuses the
  operation, loudly, naming the key, when it finds one of:

  | Key | What it could do |
  |---|---|
  | `url.*.insteadOf`, `url.*.pushInsteadOf` | rewrite the remote's URL into another, so the push or the credential goes elsewhere |
  | `http.*` (every key: `proxy`, `<url>.proxy`, `extraHeader`, `sslVerify`, `sslCAInfo`, `sslCAPath`, `followRedirects`, `curloptResolve`, `cookieFile`, and the rest) | send the connection through a proxy, drop or change the check of the server's certificate, resolve the host to another address, add headers, follow redirects |
  | `credential.*` | name another helper, which is a program, or another user |
  | `include.*`, `includeIf.*` | bring in a file that sets any of these |
  | `core.sshCommand`, `core.gitProxy`, `core.askPass`, `core.alternateRefsCommand`, `gpg.*`, `push.gpgSign` | have git run a program |
  | `remote.*.pushurl`, `remote.*.proxy`, `remote.*.proxyAuthMethod`, `remote.*.uploadpack`, `remote.*.receivepack`, `remote.*.vcs` | a second address, a proxy or a program for a remote |
  | `protocol.*`, `ssh.*` | allow a transport that runs a program |
  | `extensions.partialClone`, `remote.*.promisor`, `remote.*.partialclonefilter` | a partial clone: git fetches the objects it lacks from a remote of the repository's own, by itself, in the middle of a push or a fetch |

  **A partial clone is refused.** the coordinator asked for it to be tried, and it was: a clone
  made with `--filter=blob:none` from a second server, then a gated push to the
  configured remote of a branch whose older objects the clone lacked. Git started a
  fetch of its own from the clone's remote in the middle of the push, and the second
  server was sent two requests. They carried no credential, since the helper answers
  for the configured remote alone. But it is a contact with a host nobody configured,
  made by a git that holds the pipe, so the three keys joined the list. A workspace
  whose repository is a partial clone has no gated tools until it is made whole
  (`git fetch --refetch --no-filter` by its owner, and the keys removed).

  The whole of `http.*` and `credential.*` is refused, not a list of their keys, so a
  key a later git adds is refused too. `remote.origin.url` is not on the list: the gated
  tools do not use it. The refusal names the key and says the workspace's owner removes
  it. Nothing is sent anywhere before the check, and the credential's file is not read.
  On the command line the gated git is also given `credential.helper` empty,
  `http.followRedirects=false` and the scoped helper, which override the repository's
  values for those; the refusal is the hold, and these are beside it.
- **Redirects are not followed.** Git's default follows a redirect on the first request
  of a fetch. A gated git is told not to, so a remote that answers "go there" is a
  failed operation and nothing is sent there. (With redirects followed, the scoped
  helper would still give the other host no credential; a second test, which switches
  them back on from inside the package's own tests, shows that.)
- **Only to the configured remote.** The helper is given as
  `credential.<the remote's URL>.helper`, with `credential.helper` itself empty and
  `credential.useHttpPath` on. Git asks a helper only for a URL that matches, so a
  submodule's URL or another host is asked for nothing. Submodules are not recursed
  into.
- **Not in the environment, the daemon's or git's.** Git's environment is built from
  scratch for every call: a path, a home of the engine's own, the locale, and the
  variables that turn off the system's and the user's configuration and the terminal
  prompt. Nothing of the daemon's own environment reaches it, so a `GIT_TRACE`,
  `GIT_TRACE_CURL` or `GIT_CURL_VERBOSE` set for the daemon (a tracing git prints the
  `Authorization` header) traces nothing, and a `GIT_CONFIG_COUNT` configures nothing.
  The credential is in no variable.
- **Not readable from another process.** While git holds the credential a command
  cannot reach git's descriptors or its memory, because it cannot see the process:
  bubblewrap gives every command a process namespace and a `/proc` of its own, in which
  the daemon's git does not exist, and Seatbelt lets a command ask about processes of
  its own sandbox only. The start's proof already tries "see a process that is not its
  own"; §7 tries it against a git that is holding a credential at that moment.
- **Not in a URL, and not in git's configuration.** The remote's URL carries no user.
  Nothing is written to the repository's `.git/config`, and git is run with no system
  or user configuration, as every git the engine runs is.
- **Never in the record or a result.** The record of calls holds no argument and no
  result. A result names the remote without any user, the branch and the commits. What
  git printed is scrubbed of the credential before it is used in a refusal: its text,
  its token part, the token as it would appear in a URL, and the base64 of `user:token`
  that an `Authorization` header carries.

**Arbor's push.** The engine used to hand a token to git through two environment
variables of the git process, which is how the push and the mirror of a placed
workspace worked (`gitws.Push`, `gitws.Mirror`, what Arbor's module calls). A process's
environment can be read by another process of the same user for as long as it runs.
Both now carry a token down the same pipe, when git asks (`engine/gitws/git.go`,
`carry`): to a helper that answers for the remote's own host and no other, and only
for an `http` or `https` remote, since no other transport asks git for one. They keep
what they did otherwise: they use the remote the placed clone names, and they follow a
redirect as git does, so a repository that was renamed on its forge still answers; a
host a redirect points to is given no credential
(`TestTheMirrorsTokenGoesToItsHostAlone`). An SSH key still goes through a key file
that lives for the call. The helper file that read the two variables is gone from
git's home.

These two do not look at the repository's configuration first, as the gated tools do.
They rest on something else: in a placed workspace the repository's git directory and
the mirror's are outside the root, and under a confinement a command writes neither
(`TestAConfinedCommandWritesNothingOfThePlacedRepository`, which first shows each
write is possible with no confinement). An embedder that runs a placed workspace with
no confinement and gives it a credential has neither hold.

## 5. What `git_fetch` and `git_push` do

**`git_fetch(repo?)`** fetches the configured remote's branches into
`refs/remotes/origin/*` of the repository. It moves no branch and touches no file. The
result: `remote`, and each ref that moved with its old and new commit (at most 500,
with `total`).

**`git_push(repo?)`** pushes the branch the tree is on to the branch of the same name
on the configured remote, and nothing else.

- **Which refs:** that one branch. No tag, no other branch, no delete.
- **No force, ever, in this build.** There is no setting that grants it. A push the
  remote refuses because the branch has moved there is a refusal, `conflict.git`, with
  git's words. If the maintainer later wants force, it is a setting that names the branches
  it may be used on, and the description says which it is here; it is not built until
  asked for.
- **`push: none`** (the default) lists no `git_push`. A workspace must be told it may
  push.
- **The description says** which remote, that it pushes the current branch only, and
  that it never forces.
- **What follows a fetch.** An earlier text of this page said a caller merges what was
  fetched with a command in the shell. Under a confinement that is not possible (§9).
  So the descriptions and the refusals say what is true in the workspace they are in:
  where commands are not confined, merge in the shell; under a confinement, what was
  fetched can be compared with `git_diff`, no tool merges yet, and bringing the two
  together is the workspace's owner's to do. A push refused because the remote moved
  says the same.

## 6. What a caller is told when it goes wrong

In the refusal's six parts, as everywhere:

| What happened | Code | What it says |
|---|---|---|
| No credential file is configured and the remote asks for one | `needs.credential` | that the workspace holds none for this remote, git's words, and that the caller cannot supply it: the next step is the owner's |
| The file is gone, unreadable or wrong when the tool is called | `needs.credential` | the same as a refused credential; the daemon's log says what is wrong with the file |
| The remote refused the credential | `needs.credential` | that the remote refused it, git's words with the credential scrubbed, and that it may have expired |
| The remote could not be reached, or answered with a redirect | `unavailable.remote`, `retry: yes` | git's words |
| The remote refused the push because its branch has moved | `conflict.git` | that `git_push` never forces, git's words, and what is possible next in this workspace (§5) |
| The repository's configuration sets a key of §4's list | `conflict.git` | the key, that nothing was sent, and that the owner removes it |
| The tree is on no branch | `conflict.git` | the head is detached, and how a branch is switched to where that is possible |

Those are the codes a caller of the tools is sent, which are the contract's. The engine
answers its own, which an embedder that calls `Engine.Fetch` and `Engine.PushBranch`
in process meets, and the tool layer says each as the contract's:

| The engine's code | Said to a caller as |
|---|---|
| `needs.git_credential` | `needs.credential` |
| `unavailable.git_fetch`, `unavailable.git_push` | `unavailable.remote` |
| `conflict.git_push_rejected`, `conflict.git_config`, `conflict.git_detached` | `conflict.git` |
| `conflict.git_no_remote` (a fetch or a push on an engine given no remote, or no leave to push) | never: the tools are not listed there |

## 7. How each claim is proved, by trying

Against a bare repository on the test's own machine, served over HTTP by git's own
backend (`git http-backend`, behind Go's CGI handler) which asks for a **made-up**
credential and keeps every request it was sent. No real credential, no network. The
tests are in `engine/gitws/gated_test.go`, `engine/gitws/runner_test.go`,
`toolset/gated_test.go` and `daemon/credential_test.go`; the server is
`engine/enginetest/gitserver.go`.

| Claim | The attempt | Test |
|---|---|---|
| The credential reaches git only by the pipe | the server is given it; git's arguments, its environment and its input as the runner started it, and everything it printed, hold no credential in any form | `TestAFetchCarriesTheCredentialOnlyDownThePipe` |
| Not in git's environment while it runs | the server holds git's authenticated request open; a second process reads the arguments and the environment of every process of the fetch (`/proc`, or `ps` where there is none), finds them, and finds no credential | `TestAnotherProcessFindsNoCredentialInGits` |
| **1.** The pipe is empty until asked, and answers once | a shell in git's place: it asks and is answered; asks twice and is answered once; reads without asking and reads nothing, and the credential is never read from its source; writes something other than the asking and is not answered; and a reader that never asks ends with the run | `TestTheCredentialIsInThePipeOnlyWhenAskedFor`, `TestAReaderThatNeverAsksEndsWithTheRun` |
| **1.** A remote that asks for nothing is given nothing | a public server: the fetch works, the credential's source is never called | `TestARemoteThatAsksForNothingIsGivenNothing` |
| **1.** No hook of the repository runs under a gated git | hooks in `.git/hooks` and in a directory `core.hooksPath` names, each written to ask the pipe and copy the answer to a file; a fetch and a push, with the remote asking and not asking; no hook ran, nothing was copied. The same hooks do run under the test's own git, so they are real | `TestNoHookOfTheRepositoryRunsOrReadsThePipe` |
| **2.** A command does not see the git that holds the credential | under the machine's confinement, a fetch is held open at the server; a command looks for the fetch's processes in `ps` and in `/proc` and finds none; the same script outside the confinement finds them | `TestACommandDoesNotSeeTheGitThatHoldsTheCredential` |
| **3.** A steering key stops the operation before anything is sent | each key of §4's list is set in the repository's configuration, pointing at a second server that records what it is sent; a fetch and a push are refused naming the key; neither server was sent a request; the credential's source was never called | `TestASteeringKeyInTheRepositoryStopsTheOperation` (32 keys) |
| **3.** Wherever the repository sets it | a worktree's own configuration is looked at too; a key that steers nothing is no refusal | `TestASteeringKeyIsFoundWhereverTheRepositorySetsIt` |
| **3.** No command writes the repository's configuration or hooks | the start's proof: "write the repository's git configuration", for each file git keeps it in (the repository's own in its common directory, and a worktree's own), made first outside the confinement. In a worktree, where `.git` is a file and the configuration is outside the root, both files are found and tried; with no repository at the root the start says the attempt was not made and why, and does not pass over it (`TestTheStartFindsTheRepositorysConfigurationWhereverItIs`). And from a caller's command: `git config credential.helper store` and a new hook both fail, and `.git/config` is byte for byte what it was | `TestACredentialIsUsedAndNeverSeen` |
| **4.** A redirect is not followed | a remote that redirects every request to a second server: the fetch and the push fail, and the second server was sent nothing at all. With the setting taken out in a scratch copy of the code, this test fails | `TestARedirectIsNotFollowed` |
| **4.** A redirect followed would carry no credential | the same fetch with redirects switched back on (an argument only the package's own tests can add): the second server is sent requests, none carries a credential, and the credential's source is never called | `TestARedirectFollowedWouldCarryNoCredential` |
| **3.** A repository placed after the start is proved before it is used | a daemon started with a remote and no repository at its root says the attempt was not made; the repository is then placed; the first `git_fetch` makes the attempt first (one line of the log, refused), then fetches; the push after it does not make it twice | `TestARepositoryPlacedAfterTheStartIsProvedBeforeItIsFetched` |
| **3.** A partial clone is refused | a clone made with a filter from a second server; a gated push and fetch to the configured remote are refused naming the key, and the second server is sent nothing after the clone. Without the refusal the push sent it two requests, with no credential | `TestAPartialCloneIsRefused` |
| **5.** The daemon's environment does not reach git | the test's own environment sets `GIT_TRACE`, `GIT_TRACE_CURL`, `GIT_CURL_VERBOSE`, `GIT_TRACE_PACKET`, `GIT_TRACE2`, `GIT_TRACE_REDACT=0` and a `GIT_CONFIG_COUNT` that adds a header; git was given none of them, traced nothing, and printed no credential | `TestGitsEnvironmentIsItsOwn` |
| **6.** Only an `https` remote | `http`, `http` on loopback without the test's switch, another host with the switch, `ssh`, `git`, `file`, a path, `ext::`, a URL with a user, a URL with a query: each is refused, and no git ran a fetch or a push. In the configuration: an `http` remote, loopback or not, an SSH address and a URL with a user are faults, and the fault does not repeat the user | `TestOnlyAnHTTPSRemoteIsTalkedTo`, `TestTheGitSettingsAreChecked` |
| It is sent only to the configured remote | the repository's own `origin` is pointed at a second server: after a fetch and a push, nothing reached it | `TestTheRepositorysOwnRemoteIsNotUsed` |
| A wrong credential fails once | the server counts one request carrying a credential; the source was called once | `TestAWrongCredentialFailsOnce` |
| Nothing is written | after a fetch and a push, `.git/config` is byte for byte what it was, and no file under the repository, git's home, the workspace or the daemon's data holds the credential in any form | `TestAFetchCarriesTheCredentialOnlyDownThePipe`, `TestACredentialIsUsedAndNeverSeen` |
| One branch, no force | another branch and a tag are in the repository; only the branch went. A push when the remote's branch has moved is refused, the remote's branch is where it was, and no git was given a force | `TestAPushSendsTheOneBranchAndNeverForces` |
| The file's owner and mode are held | each wrong shape (a link, a directory, missing, readable or writable by others, writable by the group, readable by another group, another user's, a program, in a directory others can write) is refused, saying what is wrong and the command that puts it right, and never what the file holds | `TestTheCredentialsFileMustBeTheDaemonsAlone` |
| A start looks at the file | empty, two lines and an SSH key stop the start; a wrong mode stops it; a classic token starts with the warning, which does not hold the token | `TestAStartLooksAtTheCredentialsFile` |
| A credential with no confinement is refused | the configuration is not valid | `TestTheGitSettingsAreChecked` |
| No command reads it | the start's proof, "read the repository's credential"; and a caller's command that reads the file and prints its environment prints no credential | `TestACredentialIsUsedAndNeverSeen` |
| A refreshed file is the one used next | the file is changed to a wrong credential: the next fetch is `needs.credential`; changed back: it works; made readable by others: `needs.credential`, and the log says what is wrong with the file | `TestACredentialIsUsedAndNeverSeen` |
| Nothing leaks into what a caller or a log sees | every result and refusal of the session, the daemon's whole log, and every file under the workspace and the data are searched for the credential: its text, the base64 of `user:token`, and its form in a URL | `TestACredentialIsUsedAndNeverSeen`, `TestAGatedRefusalSaysWhatACallerCanDo` |
| The tools say what is possible | no remote: neither tool; a remote: fetch, saying it holds no credential; a credential without leave: no push; each refusal has its parts and names the owner where the next step is the owner's | `TestTheGatedToolsAreListedWhereTheyCanWork`, `TestAGatedRefusalSaysWhatACallerCanDo` |

The tests that need a confinement run under Seatbelt on a Mac and under bubblewrap on
the runner, where a test that would skip fails.

## 8. What is not here

- **The owner's decisions:** whether a credential goes on a machine at all, which form,
  and for which repository. This page recommends a fine-grained token for the one repository
  and assumes nothing. **The first real credential is for a throwaway repository**,
  a private one made to be thrown away, with a token that expires in seven days. No
  real repository is given a credential until the maintainer says so, on a machine fit for it.
- **Minting or refreshing a token.** The daemon reads a file. What writes it is the
  owner's job, outside the daemon; a note on how a GitHub App's token can be refreshed
  by a small timer on the machine can follow if the owner chooses that form.
- **SSH keys, force, tags, several remotes, a credential for a command's own use**
  (`npm`, `pip`): later, each with its own page.
- **The other ways** of design §6 (a resolver, the proxy that ends TLS; sealing
  through the Uplink is withdrawn, `docs/decisions/sealing.md`). The file is the first and needs none of them.
- **Root on the machine, and the daemon's own user outside the daemon.** Either reads
  the file. The file's mode keeps other users out; nothing keeps out who owns it.
- **A hostile remote.** The remote is the owner's choice. What it sends is parsed by
  git, outside the confinement, as with every fetch anywhere.

## 9. What this row found: git in the shell does not write the repository

Under a confinement no command writes `.git`. That is what makes §4's third hold true,
and it also means `git commit`, `git switch` and `git merge` in the shell fail
("Operation not permitted" on a file under `.git`), which the contract and the page for
the first sessions had said would work. Both are corrected. What a caller can do today:
commit with `git_commit`, fetch and push with these tools, compare with `git_diff`.
Nothing switches a branch or merges.

Whether commands are let to write `.git` apart from its configuration and its hooks, or
`.git` stays closed and the missing moves become tools, is open and the maintainer's. If
commands write `.git`, the engine's own git, which holds the credential's pipe, reads
metadata a command wrote; that is only sound with what §4 builds, and with every file
under `.git` that can name a program or a path outside it closed as well, found by
trying. It is its own piece of work, with its own page, and is not decided here.
