# GoFilament Delivery

The delivery screens of a [GoFilament](https://github.com/hmmdlthf/gofilament) panel: a phone screen for the people who carry deliveries, and a dispatch board for the people who hand them out.

The plugin draws and serves the screens. For your own drivers it keeps no deliveries: your app says what the jobs are by implementing two small interfaces, so a shop can serve its own orders and never hold a second copy of them. Delivery companies that work for many shops are kept by the plugin itself (`companies`).

## What is in it

| Part | What it is |
| --- | --- |
| `delivery` (Go) | Jobs, drivers, proof of delivery, and the interfaces `Driver` and `Dispatcher` |
| `deliveryapi` (Go) | The JSON API of both screens under a panel, behind the panel's own sign-in |
| `companies` (Go) | Delivery companies: people, agreed prices, jobs, cash owed, statements (`companies.Schema` for PostgreSQL) |
| `companypanel` (Go) | A company's own panel, and the screens for shops and for the platform |
| `flutter/delivery_kit` (Flutter) | `DriverScreen` and `DispatchBoard` |

**Drivers** see one big card per delivery with directions, a call button and the money to collect. They switch themselves on and off duty, record the proof you ask for (a photo, a signature or a code the customer was sent), say why something couldn't be delivered, and see what they have to hand in, what they earned and their history.

**Dispatchers** see what is ready, on the road, back, and delivered today, tick several and give them to one driver or company. Each job is saved on its own: one that is refused is named and doesn't stop the others.

The screens refresh every 20 seconds. There are no push notifications and no live location.

## Delivery companies

```go
m := companies.New(db, companies.Options{OnChange: takeIn /* StoreProof, ProofURL, CheckCode */})
companypanel.Company(panel, m, companypanel.CompanyOptions{Key: key, Registration: true})
_ = panel.Register(app)
companypanel.Routes(app.Router, panel, m)
```

A shop calls `Offer` for an order, `HandOver` when it leaves (and is billed) and `Cancel` to take it back. The company accepts it and gives it to a driver. Read `Unseen`, update the order, then call `Seen`; `OnChange` only says that there is something to read, so also sweep `Unseen` now and then. The tables belong to no tenant: use a connection that is not a shop's own session.

The database tests need `TEST_DB_URL`, and are skipped without it.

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
