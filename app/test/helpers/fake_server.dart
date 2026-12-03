import 'dart:convert';

import 'package:quest_log/core/api/api_client.dart';
import 'package:quest_log/core/api/secret_store.dart';

/// Secret store in memory.
class MemorySecretStore implements SecretStore {
  final values = <String, String>{};

  @override
  Future<String?> read(String key) async => values[key];

  @override
  Future<void> write(String key, String? value) async {
    if (value == null) {
      values.remove(key);
    } else {
      values[key] = value;
    }
  }
}

/// A Quest-Log server in memory with the auth and ITFlow endpoints. All
/// data is made up.
class FakeServer implements HttpTransport {
  FakeServer({this.username = 'techniker', this.password = 'richtig'});

  final String username;
  final String password;

  /// "METHOD /path" of every request, in order.
  final requests = <String>[];
  int refreshCalls = 0;
  bool offline = false;

  /// When set, time bookings fail with this error code.
  String? bookingError;

  /// Every booking request, also repeated ones.
  final bookings = <Map<String, Object?>>[];

  /// When set, the next booking is stored but its answer gets lost, as
  /// with a dropped connection.
  bool loseNextAnswer = false;

  /// Reply ID per booking ID of the bookings that went through.
  final booked = <String, int>{};

  String? access;
  String? refresh;
  int _counter = 0;

  Map<String, Object?> itflowStatus = {
    'configured': true,
    'last_success': DateTime(2026, 12, 1, 9).toUtc().toIso8601String(),
    'syncing': false,
    'clients': 2,
    'tickets': 3,
  };

  final clients = <Map<String, Object?>>[
    {'id': 1, 'name': 'Beispiel GmbH', 'abbreviation': 'BSP'},
    {'id': 2, 'name': 'Muster AG', 'abbreviation': 'MUS'},
  ];

  final tickets = <Map<String, Object?>>[
    {
      'id': 10,
      'client_id': 1,
      'number': 'TKT-10',
      'subject': 'Drucker tauschen',
      'status_name': 'Open',
      'priority': 'High',
      'open': true,
    },
    {
      'id': 11,
      'client_id': 2,
      'number': 'TKT-11',
      'subject': 'VPN einrichten',
      'status_name': 'New',
      'priority': 'Low',
      'open': true,
    },
  ];

  bool syncStarted = false;

  /// Makes the current access token invalid, as after its expiry.
  void expireAccess() => access = null;

  HttpResult _json(int status, Object body) =>
      HttpResult(status, jsonEncode(body));

  HttpResult _error(int status, String code, [String? message]) =>
      _json(status, {'error': code, 'message': ?message});

  HttpResult _tokens() {
    _counter++;
    access = 'qla_test_access_$_counter';
    refresh = 'qlr_test_refresh_$_counter';
    return _json(200, {
      'access_token': access,
      'token_type': 'Bearer',
      'expires_in': 900,
      'refresh_token': refresh,
      'refresh_expires_in': 5184000,
    });
  }

  @override
  Future<HttpResult> send(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
  }) async {
    if (offline) throw const ApiException(ApiException.network);
    final route = '$method ${url.path}';
    requests.add(route);
    final json = body == null
        ? const <String, Object?>{}
        : (jsonDecode(body) as Map).cast<String, Object?>();

    switch (route) {
      case 'POST /api/v1/auth/login':
        if (json['username'] != username || json['password'] != password) {
          return _error(401, 'invalid_credentials');
        }
        return _tokens();
      case 'POST /api/v1/auth/refresh':
        refreshCalls++;
        if (refresh == null || json['refresh_token'] != refresh) {
          refresh = null;
          return _error(401, 'invalid_token');
        }
        return _tokens();
    }

    if (access == null || headers['Authorization'] != 'Bearer $access') {
      return _error(401, 'unauthorized');
    }
    switch (route) {
      case 'POST /api/v1/auth/logout':
        access = null;
        refresh = null;
        return const HttpResult(204, '');
      case 'GET /api/v1/me':
        return _json(200, {'username': username});
      case 'GET /api/v1/itflow/status':
        return _json(200, itflowStatus);
      case 'GET /api/v1/itflow/clients':
        return _json(200, {'clients': clients});
      case 'GET /api/v1/itflow/tickets':
        final client = int.tryParse(url.queryParameters['client_id'] ?? '');
        return _json(200, {
          'tickets': [
            for (final t in tickets)
              if (client == null || t['client_id'] == client) t,
          ],
        });
      case 'POST /api/v1/itflow/sync':
        final started = !syncStarted;
        syncStarted = true;
        return _json(202, {'started': started});
    }
    final booking = RegExp(r'^POST /api/v1/itflow/tickets/(\d+)/time$')
        .firstMatch(route);
    if (booking != null) {
      bookings.add({'ticket_id': int.parse(booking.group(1)!), ...json});
      final error = bookingError;
      if (error != null) {
        return _error(
          error == 'itflow_rejected' ? 422 : 409,
          error,
          error == 'itflow_rejected' ? 'Ticket is closed' : null,
        );
      }
      final id = '${json['booking_id']}';
      final earlier = booked[id];
      if (earlier != null) {
        return _json(200, {'reply_id': earlier, 'replayed': true});
      }
      final replyId = 500 + bookings.length;
      booked[id] = replyId;
      if (loseNextAnswer) {
        loseNextAnswer = false;
        throw const ApiException(ApiException.network);
      }
      return _json(201, {'reply_id': replyId, 'replayed': false});
    }
    return _error(404, 'not_found');
  }

  @override
  void close() {}
}
