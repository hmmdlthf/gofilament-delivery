# Changelog

## [Unreleased]

### Added
- The driver screen: jobs, directions, call, on and off duty, proof of delivery (photo, signature or code), money to hand in, pay and history.
- The dispatch board: ready, on the way, came back, delivered today; give several deliveries to one driver or company at once.
- `delivery.Driver` and `delivery.Dispatcher`, which an app implements over its own orders, and `deliveryapi`, which serves them under a panel.
- Delivery companies that work for many shops (`companies`, PostgreSQL): their managers and drivers, prices per area that both sides agree to, jobs from offer to delivery, the cash they owe each shop, and statements. A shop reads what a company changed from a feed that keeps every change until it is taken in.
- `companypanel`: the companies' own panel, Delivery companies and Delivery statements for a shop's admin, and a list to approve and suspend companies for the platform.
- The dispatch board can decline a job (`delivery.Decliner`) and wait for a carrier to collect one (`delivery.HandsOver`).
