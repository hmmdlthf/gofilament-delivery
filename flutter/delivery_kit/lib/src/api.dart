import 'dart:convert';
import 'dart:typed_data';

import 'package:gofilament_admin/gofilament_admin.dart';

Map<String, dynamic> _map(Object? v) =>
    v is Map ? Map<String, dynamic>.from(v) : const {};

List<Map<String, dynamic>> _maps(Object? v) => [
      for (final x in (v is List ? v : const []))
        if (x is Map) Map<String, dynamic>.from(x),
    ];

int _int(Object? v) => v is num ? v.toInt() : 0;
String _str(Object? v) => v == null ? '' : '$v';
DateTime? _time(Object? v) =>
    v is String ? DateTime.tryParse(v)?.toLocal() : null;

/// One delivery. Amounts are in hundredths.
class DeliveryJob {
  DeliveryJob.fromJson(Map<String, dynamic> j)
      : id = _str(j['id']),
        number = _str(j['number']),
        status = _str(j['status']),
        shop = _str(j['shop']),
        pickupAddress = _str(j['pickup_address']),
        pickupPhone = _str(j['pickup_phone']),
        customer = _str(j['customer']),
        phone = _str(j['phone']),
        address = _str(j['address']),
        area = _str(j['area']),
        items = [
          for (final i in (j['items'] is List ? j['items'] as List : const []))
            '$i',
        ],
        note = _str(j['note']),
        collect = _int(j['collect']),
        currency = _str(j['currency']),
        due = _time(j['due']),
        window = _str(j['window']),
        late = j['late'] == true,
        outAt = _time(j['out_at']),
        deliveredAt = _time(j['delivered_at']),
        carrier =
            j['carrier'] is Map ? Carrier.fromJson(_map(j['carrier'])) : null,
        reason = _str(j['reason']),
        proof = _str(j['proof']),
        proofUrl = _str(j['proof_url']),
        handedIn = j['handed_in'] == true,
        pay = _int(j['pay']);

  final String id, number;

  /// offered, ready, assigned, out, delivered or failed.
  final String status;
  final String shop, pickupAddress, pickupPhone;
  final String customer, phone, address, area, note, currency, window;
  final List<String> items;
  final int collect, pay;
  final DateTime? due, outAt, deliveredAt;
  final bool late, handedIn;
  final Carrier? carrier;
  final String reason;

  /// What the driver must show: photo, signature, code or ''.
  final String proof;
  final String proofUrl;

  bool get open =>
      status == 'out' || status == 'assigned' || status == 'offered';
  String get money => formatMoney(collect / 100, currency);
}

/// Who a delivery can go out with: a driver or a delivery company.
class Carrier {
  Carrier.fromJson(Map<String, dynamic> j)
      : id = _str(j['id']),
        name = _str(j['name']),
        kind = _str(j['kind']),
        out = _int(j['out']),
        onDuty = j['on_duty'] == true;

  final String id, name, kind;
  final int out;
  final bool onDuty;
  bool get isCompany => kind == 'company';
}

/// The signed-in driver and their deliveries.
class DriverHome {
  DriverHome.fromJson(Map<String, dynamic> j)
      : name = _str(_map(j['me'])['name']),
        onDuty = _map(j['me'])['on_duty'] == true,
        currency = _str(_map(j['me'])['currency']),
        toHandIn = _int(_map(j['me'])['to_hand_in']),
        pay = _int(_map(j['me'])['pay']),
        jobs = [for (final m in _maps(j['jobs'])) DeliveryJob.fromJson(m)];

  final String name, currency;
  final bool onDuty;
  final int toHandIn, pay;
  final List<DeliveryJob> jobs;
}

/// What a dispatch board shows.
class BoardData {
  BoardData.fromJson(Map<String, dynamic> j)
      : jobs = [for (final m in _maps(j['jobs'])) DeliveryJob.fromJson(m)],
        carriers = [for (final m in _maps(j['carriers'])) Carrier.fromJson(m)],
        places = [
          for (final m in _maps(j['places']))
            (id: _str(m['id']), name: _str(m['name'])),
        ],
        place = _str(j['place']),
        mayAssign = j['may_assign'] == true,
        mayDecline = j['may_decline'] == true,
        mayHandOver = j['may_hand_over'] == true;

  final List<DeliveryJob> jobs;
  final List<Carrier> carriers;
  final List<({String id, String name})> places;
  final String place;
  final bool mayAssign;

  /// The jobs are offered by others and can be turned down (a company).
  final bool mayDecline;

  /// Carriers collect later: say when a job left, or take it back.
  final bool mayHandOver;
}

/// The result of handing out several deliveries at once.
class AssignResult {
  AssignResult.fromJson(Map<String, dynamic> j)
      : board = BoardData.fromJson(_map(j['board'])),
        assigned = _int(j['assigned']),
        refused = {
          for (final m in _maps(j['refused'])) _str(m['id']): _str(m['error']),
        };

  final BoardData board;
  final int assigned;

  /// Job id -> why it wasn't handed out.
  final Map<String, String> refused;
}

/// The delivery API of the panel [api] is signed in to.
class DeliveryApi {
  DeliveryApi(this.api);

  final AdminApi api;

  Future<DriverHome> driver() async =>
      DriverHome.fromJson(_map(await api.get('/delivery/driver')));

  Future<DriverHome> setDuty(bool on) async => DriverHome.fromJson(
        _map(await api.send('POST', '/delivery/driver/duty', {'on_duty': on})),
      );

  Future<DriverHome> _job(
    String id,
    String act,
    Map<String, dynamic> body,
  ) async =>
      DriverHome.fromJson(
        _map(
          await api.send(
            'POST',
            '/delivery/driver/jobs/${Uri.encodeComponent(id)}/$act',
            body,
          ),
        ),
      );

  Future<DriverHome> accept(String id) => _job(id, 'accept', const {});
  Future<DriverHome> decline(String id, String reason) =>
      _job(id, 'decline', {'reason': reason});
  Future<DriverHome> failed(String id, String reason) =>
      _job(id, 'failed', {'reason': reason});
  Future<DriverHome> delivered(
    String id, {
    Uint8List? image,
    String code = '',
    String receiver = '',
  }) =>
      _job(id, 'delivered', {
        if (image != null) 'image': base64Encode(image),
        if (code.isNotEmpty) 'code': code,
        if (receiver.isNotEmpty) 'receiver': receiver,
      });

  Future<({List<DeliveryJob> jobs, bool more})> history(int page) async {
    final m = _map(
      await api.get('/delivery/driver/history', {'page': '$page'}),
    );
    return (
      jobs: [for (final j in _maps(m['jobs'])) DeliveryJob.fromJson(j)],
      more: m['more'] == true,
    );
  }

  Future<BoardData> board(String place) async => BoardData.fromJson(
        _map(
          await api
              .get('/delivery/board', {if (place.isNotEmpty) 'place': place}),
        ),
      );

  Future<AssignResult> assign(
    List<String> jobs,
    String carrier,
    String place,
  ) async =>
      AssignResult.fromJson(
        _map(
          await api.send('POST', '/delivery/board/assign', {
            'jobs': jobs,
            'carrier': carrier,
            'place': place,
          }),
        ),
      );

  Future<BoardData> mark(
    String id,
    String act,
    String place, {
    String reason = '',
  }) async =>
      BoardData.fromJson(
        _map(
          await api.send(
            'POST',
            '/delivery/board/jobs/${Uri.encodeComponent(id)}/$act',
            {'reason': reason, 'place': place},
          ),
        ),
      );

  /// Opens a link of the server, such as a proof's photo.
  Future<bool> open(String url) =>
      openLink(Uri.parse(api.baseUrl).resolve(url).toString());
}

/// "14:05".
String clock(DateTime t) =>
    '${t.hour.toString().padLeft(2, '0')}:${t.minute.toString().padLeft(2, '0')}';
