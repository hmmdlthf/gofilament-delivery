# GoFilament Delivery

The delivery screens of a [GoFilament](https://github.com/hmmdlthf/gofilament) panel: a phone screen for the people who carry deliveries, and a dispatch board for the people who hand them out.

The plugin draws and serves the screens. For your own drivers it keeps no deliveries: your app says what the jobs are by implementing two small interfaces, so a shop can serve its own orders and never hold a second copy of them. Delivery companies that work for many shops are kept by the plugin itself (`companies`).

## What is in it

| Part | What it is |
| --- | --- |
| `delivery` (Go) | Jobs, drivers, proof of delivery, and the interfaces `Driver` and `Dispatcher` |
| `deliveryapi` (Go) | The JSON API of both screens under a panel, behind the panel's own sign-in |
| `companies` (Go) | Delivery companies: people, agreed prices, jobs, cash owed, statements (`companies.Schema` for PostgreSQL). Outside couriers too: accounts, booking, labels, tracking |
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

### Orders nearby

A company can also take orders from shops it never met. Under Orders nearby it enters where its drivers wait, how far they go to collect, and its prices. A shop sends an order to the nearest one:

```go
r, err := m.SendNearby(ctx, companies.Search{Shop: shop, Latitude: lat, Longitude: lng, MaxFee: 50000, MaxCash: 1000000},
	offer, time.Time{}, 5*time.Minute, nil)
// every minute: takes back what wasn't answered in time
_ = m.ExpireOffers(ctx, 100)
// for a Declined record from Unseen that has a SearchAt: ask the next one
r, err = m.SendNearby(ctx, search, offer, *declined.SearchAt, 5*time.Minute, nil)
```

- Only approved companies with a driver on duty, the shop's currency and a price for the address are asked. Among those about as near (2 km), the cheaper one goes first.
- Prices a shop agreed with a company stay as they are. A company either side stopped working with isn't asked.
- `MaxCash` is how much of the shop's money a company it has no agreement with may hold; 0 means only orders that are already paid.
- The platform can take a fee of these deliveries: `companypanel.NetworkFees` is its screen for the fee, who owes it and who paid. Companies see it on their dashboard.
- A company sees the address and the price before it answers, and the customer's name and number after it accepted.

### Customers of a company's own

A company can also deliver for people who don't use your app: a shop with another till, an office. It adds them under Own customers with their prices (by area, by kilometre, more in busy hours) and types in their deliveries under Own deliveries, or gives them a page where they send deliveries themselves:

```go
companypanel.SendPages(app.Router, m, localeOfRequest) // exempt companypanel.SendPath from CSRF checks
companypanel.Company(p, m, companypanel.CompanyOptions{SiteURL: "https://example.com", ...})
```

These go over the same board and driver screens. The driver says when one was collected, as no shop does. The company makes and settles the statements with these customers itself.

Under Drivers & managers a manager sets what a driver earns of each delivery. Drivers' cash and pay shows what each one holds and earned until it is settled, and Profit what is left each month after the platform's fees and the drivers' pay.

## Outside couriers

A courier such as Koombiyo has its own system: orders are booked over its API. The couriers themselves are in golaravel's [`pkg/courier`](https://github.com/hmmdlthf/golaravel/blob/master/docs/couriers.md); this plugin keeps the accounts and the parcels.

```go
m := companies.New(db, companies.Options{
	Couriers:  []courier.Courier{koombiyo.New(koombiyo.Options{})},
	Encrypter: session.NewEncrypter(key), // the keys are kept encrypted
})
shop.Resource(companypanel.Couriers(m, companypanel.CourierOptions{Shop: shopOf, May: mayManage, SiteURL: url}))
platform.Resources(companypanel.Couriers(m, companypanel.CourierOptions{May: isStaff, SiteURL: url}),
	companypanel.CourierBalances(m, "Billing", isStaff))
companypanel.CourierHooks(app.Router, m) // status updates, when the courier sends them
// every minute:
_ = m.CheckCouriers(ctx, 50)
```

- A shop enters its own keys, and the courier pays the shop. Or the platform enters its keys and offers them: shops then need none, the courier pays the platform, and Courier balances shows what the platform owes each shop.
- `Offer` with a `Parcel` books at once, or refuses with the courier's reason. When the courier doesn't answer, it asks whether the parcel was booked instead of booking it twice.
- `Cancel` cancels the booking. `HandOver` refuses when the money to collect changed since the booking.
- A parcel is only delivered when the courier says so. One the courier sends back stays on the road, with what the courier says about it, until the shop has it again.
- A status update from outside is never believed: it only makes the plugin ask the courier.
- A `Dispatcher` that is also a `delivery.Sender` gets the board's courier screens: staff check the city of each order, send several at once, print the labels and ask for a pickup.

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
