# Users and access

Everyone who uses the dashboard has their own login. There are two roles:

| | Member | Admin |
|---|---|---|
| See all errors and monitoring data | Yes | Yes |
| Resolve, ignore and assign issues | Yes | Yes |
| Manage projects and API keys | No | Yes |
| Manage alerts and Redis servers | No | Yes |
| Manage users and settings, and read the audit log | No | Yes |

## Add a user

Users are added on the command line. The password is read from standard input, so it doesn't show up in the process list:

```bash
echo 'a-long-password' | docker exec -i faultbox \
  /usr/local/bin/faultbox user create --email sam@example.com --role member
```

Passwords need at least 12 characters. **Without `--role`, the new user is an admin.**

## Change a role

Open **Settings → Users**. The page also shows who uses two-factor login and how many browsers each user is logged in on, and can log someone out everywhere.

## Two-factor login

Each user can turn this on under **Account**, with any authenticator app. Save the recovery codes: each one logs you in once if you lose your phone.

## Someone can't log in

For a forgotten password:

```bash
echo 'a-new-long-password' | docker exec -i faultbox \
  /usr/local/bin/faultbox user reset-password --email sam@example.com
```

This also logs them out everywhere. For a lost phone:

```bash
docker exec faultbox /usr/local/bin/faultbox user disable-mfa --email sam@example.com
```

After 5 failed logins for one email address, or 10 from one IP address, logging in is blocked for a while. The count covers the last 15 minutes.

## Audit log

**Settings → Audit log** shows logins, and changes to users, roles, projects, alerts, Redis servers and settings. Filter it to failed logins, accounts or other changes. Entries are kept for a year.
