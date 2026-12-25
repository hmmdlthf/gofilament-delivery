# GoFilament Delivery

The delivery screens of a [GoFilament](https://github.com/hmmdlthf/gofilament) panel: a phone screen for the people who carry deliveries, and a dispatch board for the people who hand them out.

The plugin draws and serves the screens. It keeps no deliveries itself: your app says what the jobs are by implementing two small interfaces, so a shop can serve its own orders and never hold a second copy of them.

## What is in it

| Part | What it is |
| --- | --- |
| `delivery` (Go) | Jobs, drivers, proof of delivery, and the interfaces `Driver` and `Dispatcher` |
| `deliveryapi` (Go) | The JSON API of both screens under a panel, behind the panel's own sign-in |
| `flutter/delivery_kit` (Flutter) | `DriverScreen` and `DispatchBoard` |

**Drivers** see one big card per delivery with directions, a call button and the money to collect. They switch themselves on and off duty, record the proof you ask for (a photo, a signature or a code the customer was sent), say why something couldn't be delivered, and see what they have to hand in, what they earned and their history.

**Dispatchers** see what is ready, on the road, back, and delivered today, tick several and give them to one driver or company. Each job is saved on its own: one that is refused is named and doesn't stop the others.

The screens refresh every 20 seconds. There are no push notifications and no live location.

## Use it

```go
import (
	"github.com/hmmdlthf/gofilament-delivery/delivery"
	"github.com/hmmdlthf/gofilament-delivery/deliveryapi"
)

panel.Page(filament.FlutterPage("driver", "My deliveries").Icon("truck"))
panel.StartPage("driver") // a panel of its own for drivers
_ = panel.Register(app)

deliveryapi.Register(app.Router, panel, deliveryapi.Options{
	Driver: func(ctx *filament.Context) (delivery.Driver, error) {
		return myDriver(ctx.User()) // only this driver's jobs
	},
	Dispatcher: func(ctx *filament.Context) (delivery.Dispatcher, error) {
		return myBoard(ctx.User())
	},
	Isolated: inSavepoint, // each job of a bulk assignment on its own
})
```

Return a `delivery.Error` for a message the user should read. Any other error is logged, and the user is told that something went wrong. Requests that fail answer with a status of 400 or more, so middleware that rolls a request back on those does the right thing.

In the Flutter app, check this repository and `gofilament` out beside it:

```yaml
dependencies:
  delivery_kit:
    path: ../../gofilament-delivery/flutter/delivery_kit
```

```dart
AdminPage(
  id: 'driver',
  label: 'My deliveries',
  serverControlled: true,
  builder: (context, admin) => DriverScreen(api: admin.api),
),
```

`Proof.Check` refuses a delivery without the photo, signature or code; checking that a code is the right one, and limiting wrong guesses, is the app's job.

## Tests

```
go test ./...
cd flutter/delivery_kit && flutter test
```
