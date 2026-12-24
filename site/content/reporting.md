# Manual reporting

Most things are reported for you. Use these methods to report an error you handled yourself, or to add details that help you find the cause.

## Report an exception or a message

```php
use Faultbox\Laravel\Facades\Faultbox;

try {
    $gateway->charge($order);
} catch (PaymentFailed $e) {
    Faultbox::captureException($e, ['order_id' => $order->id]);
}

Faultbox::captureMessage('Payment reconciliation failed', 'error');
```

Laravel's own `report($e)` works too.

## Add context

Context is sent with every later event in the same request or job:

```php
Faultbox::setContext([
    'payment_reference' => 'REF-123',
    'operation' => 'payment-reconciliation',
]);
```

It's cleared when the request or job ends. Context you set in a service provider is kept.

Values under keys such as `password`, `token` or `secret` are replaced with `[redacted]`.

## Set the user

The logged-in user's ID is sent automatically. To send something else:

```php
Faultbox::setUser(['id' => (string) $user->id]);
```

## Leave out exceptions

Anything in Laravel's `dontReport` is skipped already. To leave out exceptions only from Faultbox, [publish the config file](laravel-settings.md#publish-the-config-file) and list the classes under `ignore_exceptions`.

## In your tests

```php
$fake = Faultbox::fake();

$this->post('/checkout')->assertStatus(500);

$fake->assertExceptionSent(PaymentFailed::class);
```

Nothing is sent while the fake is in place. There's also `assertSent()` with a callback, `assertNothingSent()` and `queueFailures()`.
