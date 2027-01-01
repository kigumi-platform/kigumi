# Using kigumi

For everyone whose company runs a kigumi portal. You need no knowledge of how it is set up.

Portals differ: the people who run yours choose what is in it. If something on this page isn't there, it isn't installed, or you don't have permission. Ask them.

| I want to | Go to |
|---|---|
| Find a service, or who owns it | [Find things](#find-things) |
| Put my service in the catalog | [Add your service](#add-your-service) |
| Get a routine task done | [Start a workflow](#start-a-workflow) |
| Get fewer notifications, or more | [Choose your notifications](#choose-your-notifications) |
| Call kigumi from a script or CI | [Use it from a script](#use-it-from-a-script) |

## Find things

Open **Catalog** in the sidebar and type in the search box. Filters narrow the list by kind, type, owner and more.

An entity's page has what people know about it:

- **Overview:** what it is, its owner and links.
- **Relations:** what it depends on, and what depends on it. Look here before you change something.
- **More tabs,** such as docs, API definitions, runs or pull requests.

Click the star of what you use often. Your starred entities come first in search and in forms.

**It says "Limited"?** You can find this entity, but not read it. Its owner is shown, so ask them for access.

## Add your service

Describe it in a file called `catalog-info.yaml`, in your service's repository:

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: receipts
  title: Receipts
  description: Stores and finds customer receipts.
spec:
  type: service
  lifecycle: production
  owner: my-team
```

`owner` is your team's name in the catalog. To find it, filter the catalog by kind Group.

Check the file before you merge it:

```sh
kigumi catalog validate catalog-info.yaml
```

Then merge it. If your portal already reads your repository, the service shows up by itself. If not, ask the people who run the portal which repositories it reads.

**It doesn't show up?** Open the catalog's **Problems** page. It names the file and line of each mistake.

There is more you can add, such as APIs, dependencies and docs. [Catalog entities](catalog-entities.md) has an example of every kind.

## Start a workflow

1. Open **Workflows** in the sidebar, or the **Workflows** tab of the entity it is about. From there, some fields are already filled in.
2. Pick one and fill in the form.
3. Check the summary and start it.

The run shows its steps and logs while it works. Later, find it on the **Runs** tab of the entity.

**A choice is greyed out?** You don't have permission to use it here.

**A run is waiting?** Someone must approve it. If that is you, **Approve** and **Reject** are on the run.

## Choose your notifications

The bell in the top bar has what is new for you. To change what reaches you, open **Settings** in the user menu, then **Notifications**. You can turn topics off, get some by email, or silence everything for a while.

**Settings** also has your theme, your time zone and the devices you are signed in on.

## Use it from a script

With the `kigumi` command, sign in once in your browser:

```sh
kigumi auth login --server https://kigumi.example.com
kigumi auth status
```

For anything else, make an API token: **Settings**, then **API tokens**, then **New token**. Copy it at once, as it is shown only one time.

```sh
curl -H "Authorization: Bearer $KIGUMI_API_TOKEN" https://kigumi.example.com/_kigumi/me
```

- **To see what a script can call,** click your name and open **API reference** under Help. You can try each request there.
- A token can do what you can do, or less. Choose only what the script needs.
- Treat it like a password. If it leaks, revoke it on the same page.
- **For CI,** don't use your own token: it stops when you leave. Ask for a [service account](concepts.md#who-is-asking) for your team.

The [command line](cli.md) page has every command.
