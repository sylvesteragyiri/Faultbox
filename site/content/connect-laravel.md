# Connect your Laravel app

The `faultbox/laravel` package reports from your app to Faultbox. It registers itself, so there's no code to add.

## 1. Create a project

In Faultbox, open **Projects → New project**. Use one project for each Laravel app.

Copy the API key. It's **shown only once**, because Faultbox stores only a hash of it. If you lose it, open the project and choose **Regenerate key**.

You can list the environments the project accepts, such as `production, staging`. Leave the list empty to accept any.

## 2. Install the package

Run this in your Laravel app's directory:

```bash
composer config repositories.faultbox vcs https://github.com/sylvesteragyiri/faultbox-laravel
composer require faultbox/laravel:dev-main
```

## 3. Add your settings

Add these to the app's `.env`:

```ini
FAULTBOX_DSN=http://localhost:8080
FAULTBOX_API_KEY=fbx_...

# Optional
FAULTBOX_RELEASE=1.4.2
FAULTBOX_ENVIRONMENT=production
```

- `FAULTBOX_DSN` is the address **your app** uses to reach Faultbox. See [Which address to use](#which-address-to-use).
- `FAULTBOX_RELEASE` is a version, Git tag or commit. It shows you which release an issue started in.
- `FAULTBOX_ENVIRONMENT` is the same as `APP_ENV` unless you set it.

Nothing is sent until both the DSN and the API key are set, so local machines and CI stay quiet.

## 4. Send a test event

```bash
php artisan config:clear
php artisan faultbox:test
```

The test exception appears under **Issues** in a moment. If it doesn't, the command tells you why, and [Troubleshooting](troubleshooting.md) lists the fixes.

## 5. Restart long-running processes

Queue workers and Octane keep your old code in memory. Restart whichever you use:

```bash
php artisan queue:restart
php artisan horizon:terminate
php artisan octane:reload
```

That's all. Exceptions, failed jobs, requests and the rest are now reported automatically.

## Which address to use

| Your app runs | Faultbox runs | `FAULTBOX_DSN` |
|---|---|---|
| On your computer (`artisan serve`, Herd, Valet) | In Docker, on the same computer | `http://localhost:8080` |
| In Docker, on the same machine | In Docker | `http://faultbox:8080`, after [joining its network](#join-the-faultbox-network) |
| On another server | Behind your domain | `https://errors.example.com` |

> **Inside a container, `localhost` is the container itself.** If your app runs in Docker, `http://localhost:8080` won't reach Faultbox.

### Join the Faultbox network

Add this to your app's Compose file. Do the same for its queue worker and scheduler services:

```yaml
services:
  app:
    networks:
      - default
      - faultbox

networks:
  faultbox:
    external: true
```

With Laravel Sail, the service is called `laravel.test` and its own network is `sail`.

## Update the package

```bash
composer update faultbox/laravel
```

Then [restart long-running processes](#5-restart-long-running-processes). Update the [Faultbox server](data.md#upgrade-faultbox) first, so that it understands anything new the package sends.

## Turn it off

Set `FAULTBOX_ENABLED=false` to stop all reporting. You can also turn off one kind of data at a time: see [Laravel settings](laravel-settings.md).
