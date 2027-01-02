# Changelog

## [Unreleased]

### Added
- **Arabic** for the screens of drivers, dispatch and delivery companies. The words are in `words/`; a gofilament panel with `Locales("en", "ar")` uses them by
  itself.
- The driver screen: jobs, directions, call, on and off duty, proof of delivery (photo, signature or code), money to hand in, pay and history.
- The dispatch board: ready, on the way, came back, delivered today; give several deliveries to one driver or company at once.
- `delivery.Driver` and `delivery.Dispatcher`, which an app implements over its own orders, and `deliveryapi`, which serves them under a panel.
- Delivery companies that work for many shops (`companies`, PostgreSQL): their managers and drivers, prices per area that both sides agree to, jobs from offer to delivery, the cash they owe each shop, and statements. A shop reads what a company changed from a feed that keeps every change until it is taken in.
- For the shop's side of a job: `Manager.OpenJobs`, and `Manager.Finish`, with which the shop ends a job itself when the company can't. `HandOver` and `Finish` can be repeated, for an app whose own change was lost.
- `companypanel`: the companies' own panel, Delivery companies and Delivery statements for a shop's admin, and a list to approve and suspend companies for the platform. `ShopOptions.SignUpURL` tells shops where a company makes its account.
- The dispatch board can decline a job (`delivery.Decliner`) and wait for a carrier to collect one (`delivery.HandsOver`).
- The network: a company says where its drivers wait, how far they go to collect and its prices (`companypanel`, Orders nearby), and a shop's order goes to the nearest one that can take it (`Manager.SendNearby`, `Nearby`). One that says no or doesn't answer in time (`ExpireOffers`) is followed by the next. A shop limits the price and the cash a company it has no agreement with may hold. The customer's name and number are shown once a company accepts. `CompanyOptions.Currencies` sets the currencies to choose from. Run the changed `companies.Schema` again.
- Network fees: the platform takes an amount, a percentage of the company's price or both for each delivery the network brings a company (`Manager.SetNetworkFee`, `FeesOwed`, `FeesPaid`, `companypanel.NetworkFees`). Shops and companies with an agreement have none.
- `Options.OnCompany` hears of companies that sign up, are approved or are suspended.
- `delivery.Job.AnswerBy`: the board shows until when an offer waits.
- Outside couriers, with golaravel's `pkg/courier` (Koombiyo first): `Options.Couriers`, a shop's own account or the platform's offered to shops, encrypted keys, booking, labels, pickups, tracking and returns. `companypanel.Couriers` and `companypanel.CourierBalances` are the screens, and `delivery.Sender` adds couriers to the dispatch board. Run the changed `companies.Schema` again: it adds the new columns.
