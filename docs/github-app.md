# GitHub App

home-ci connects to GitHub through a GitHub App. You make the App one time,
on your GitHub account. Each of your hosts uses it.

## What the App can do

The App has these repository permissions:

- Administration (write). GitHub has no runners for a personal account, so
  home-ci adds each runner to the repository of its job. That needs this
  permission.
- Actions (read), to find the jobs that wait.
- Metadata (read).

The App has no webhook. Each host asks GitHub for jobs each 30 seconds.

## Make the App

Press **3** (Configuration), then **1** (GitHub connection), and answer `n`. Or type `create-app`.

- GitHub makes the App on the account that your browser is signed in to.
- The name of an App must be unique on GitHub. home-ci gives the name
  `home-ci-` and 6 random characters. You can change the name on GitHub's
  form.
- Then install the App on your account. Select only the repositories that
  use home-ci.
- `create-app --organization NAME` makes the App in an organization.

## Use the App on more hosts

Each host has its own key. Do not copy a key from one host to another.

1. On the new host, open <https://github.com/settings/apps>. Select
   **Edit** next to your App.
2. Select **Credentials**, then the **Key pairs** tab. Make a new key. Your
   browser downloads it.
3. In home-ci's menu, press **3**, then **1**, and answer `y`.
4. Type the App ID and the accounts. home-ci finds the newest key in
   Downloads. If it asks for the path: on the Mac, drag the key into the
   window. On the PC, right-click the key in File Explorer, select **Copy as
   path**, and paste it with Ctrl+V.
5. home-ci keeps its own copy of the key. Let home-ci delete the download.

To remove a host, delete its key on the **Key pairs** tab.

The command is `configure-github --app-id ID --private-key FILE --owner
ACCOUNT`. Use `--owner` one time for each account. To add an account later,
type the command again with all the accounts.

## Run the jobs of other accounts

To run the jobs of an organization or of another person:

1. When you make the App, answer `y` to the second question and type the
   names. home-ci makes the App public, so other accounts can install it.
   home-ci runs only the jobs of the accounts that you name.
2. Send the install link to the owner of each account. home-ci shows the
   link.
3. The owner installs the App on the repositories that you will run.

Before they install the App, tell them these two things:

- Their jobs, also pull requests, run on your computers, each in a new VM.
  Pull requests from forks do not run ([Security](security.md)).
- The App gets Administration (write) on their repositories. With the App's
  key, you can change their settings and collaborators, and delete them.

A person who runs home-ci on their own computers makes their own App. Do
not send your key to another person. With your key, they can get a token
for each account that has your App.

Two people can serve the same repository. Each job goes to the first runner
that is ready. home-ci stops the VM that gets no job.
