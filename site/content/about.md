# Why Faultbox exists

Faultbox started with a monitoring plan I couldn't justify paying for, and a slowdown I couldn't explain.

I build Laravel projects on contract. To keep an eye on them, I used the free plan of Laravel Nightwatch. On those projects, its monthly events ran out within a few days. The paid plan would have come out of my profit on each project.

## The two seconds I couldn't explain

The bigger problem was one I had caused myself. I had Nightwatch enabled in an app without giving it a token. In my setup, that added about **two seconds to every request**.

I hadn't read the documentation, so I didn't know. I thought my system design was wrong, and I set out to fix it. I added AWS SQS and other services to do work that Laravel does easily out of the box.

The app got more complicated, and the design had never been the problem.

## What I wanted instead

- **It runs on what you already have.** One small program with a SQLite file, designed for 128 MB of memory and half a CPU core. It can share a server with your app.
- **It has no event quota.** You choose how long to keep data, and your disk is the limit. A [rate limit](configuration.md#limits) only guards against runaway loops.
- **A missing setting can't slow your app down.** Without an address and an API key, the package sends nothing. If Faultbox is down, strict [time limits](how-it-works.md#what-happens-when-faultbox-is-down) keep your app running.
- **It's strict about security.** Stack traces say a lot about an app. Sensitive values are removed twice, saved passwords are encrypted, and the container is [locked down](security.md) from the start.

## Who makes it

Faultbox is designed and developed by **Sylvester Agyiri**.

- GitHub: [sylvesteragyiri](https://github.com/sylvesteragyiri)
- Source code: [Faultbox server](https://github.com/sylvesteragyiri/Faultbox) and [Laravel package](https://github.com/sylvesteragyiri/faultbox-laravel)
- Questions and bugs: [GitHub issues](https://github.com/sylvesteragyiri/Faultbox/issues)

It's open source under the Apache 2.0 license.
