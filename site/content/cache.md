# Cache

The **Cache** page shows how well your cache works: hits, misses, writes, deletes and failed writes, per day and per key pattern.

Patterns with failed writes come first, then the busiest. Select a column heading to sort by it. If your app uses more than one cache store, each store's totals are listed too; select one to see only its patterns.

## Read the page

- **A low hit rate** means a key is looked up often but rarely found. It may expire too soon, or never be written.
- **Failed writes** mean the store is refusing data. It may be full or unreachable.
- **Hit rate** is hits as a share of all reads. Rates under 50% are highlighted. Sort by it to see the lowest first.

## Keys become patterns

Changing parts of a key are replaced inside your app before anything is sent. `users:42:profile` and `users:97:profile` are both counted as `users:*:profile`. Values are never sent.

Each project keeps up to 1,000 patterns a day. If you reach that, your keys probably contain something that changes every time, and new ones are counted as `(other)`.

## Leave out keys

Laravel's own bookkeeping keys are already ignored. To leave out more, [publish the config file](laravel-settings.md#publish-the-config-file) and add patterns to `cache.ignore`, matched against the full key. `*` is a wildcard.

To stop counting altogether, set `FAULTBOX_CACHE_ENABLED=false`.
