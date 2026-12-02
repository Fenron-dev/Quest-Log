import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'secret_store.dart';

/// Error from the Quest-Log server or on the way to it.
class ApiException implements Exception {
  const ApiException(this.code, {this.status = 0, this.message});

  /// The server's error code (e.g. `ticket_closed`) or one of the local
  /// codes below.
  final String code;

  /// HTTP status; 0 when no answer arrived.
  final int status;

  /// Extra text from the server, e.g. ITFlow's reason for a refusal.
  final String? message;

  /// No connection, timeout or connection dropped.
  static const network = 'network';

  /// The server's certificate was not accepted.
  static const certificate = 'certificate';

  /// The answer was not what a Quest-Log server sends.
  static const badResponse = 'bad_response';

  /// Not signed in (any more).
  static const signedOut = 'signed_out';

  /// The device's secure storage did not work.
  static const storage = 'storage';

  @override
  String toString() => 'ApiException($code, $status)';
}

/// One HTTP answer.
class HttpResult {
  const HttpResult(this.status, this.body);

  final int status;
  final String body;
}

/// Sends HTTP requests: [IoHttpTransport] in the app, fakes in tests.
/// Throws [ApiException] when no answer arrives.
abstract class HttpTransport {
  Future<HttpResult> send(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
  });

  void close();
}

class IoHttpTransport implements HttpTransport {
  IoHttpTransport()
    : _client = HttpClient()
        ..connectionTimeout = const Duration(seconds: 10)
        ..idleTimeout = const Duration(seconds: 15)
        ..userAgent = 'Quest-Log';

  final HttpClient _client;

  static const _timeout = Duration(seconds: 30);
  static const _maxBody = 4 << 20;

  @override
  Future<HttpResult> send(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
  }) async {
    try {
      final req = await _client.openUrl(method, url).timeout(_timeout);
      // A redirect could carry the token to another address.
      req.followRedirects = false;
      headers.forEach((name, value) => req.headers.set(name, value));
      if (body != null) {
        req.headers.contentType = ContentType.json;
        req.add(utf8.encode(body));
      }
      final res = await req.close().timeout(_timeout);
      final bytes = <int>[];
      await for (final chunk in res.timeout(_timeout)) {
        bytes.addAll(chunk);
        if (bytes.length > _maxBody) {
          throw const ApiException(ApiException.badResponse);
        }
      }
      return HttpResult(
        res.statusCode,
        utf8.decode(bytes, allowMalformed: true),
      );
    } on TlsException {
      throw const ApiException(ApiException.certificate);
    } on SocketException {
      throw const ApiException(ApiException.network);
    } on HttpException {
      throw const ApiException(ApiException.network);
    } on TimeoutException {
      throw const ApiException(ApiException.network);
    }
  }

  @override
  void close() => _client.close(force: true);
}

/// Turns what the user typed into the server's base address. Only https;
/// no credentials, query or fragment. Returns null when it is not usable.
Uri? normalizeServerUrl(String input) {
  var text = input.trim();
  if (text.isEmpty) return null;
  if (!text.contains('://')) text = 'https://$text';
  final uri = Uri.tryParse(text);
  if (uri == null ||
      uri.scheme.toLowerCase() != 'https' ||
      uri.host.isEmpty ||
      uri.userInfo.isNotEmpty ||
      uri.hasQuery ||
      uri.hasFragment) {
    return null;
  }
  var path = uri.path;
  while (path.endsWith('/')) {
    path = path.substring(0, path.length - 1);
  }
  return Uri(
    scheme: 'https',
    host: uri.host.toLowerCase(),
    port: uri.hasPort ? uri.port : null,
    path: path,
  );
}

/// Short name of this device's system, shown in the server's session list.
String deviceLabel() {
  if (Platform.isAndroid) return 'Android';
  if (Platform.isIOS) return 'iOS';
  if (Platform.isMacOS) return 'macOS';
  if (Platform.isWindows) return 'Windows';
  if (Platform.isLinux) return 'Linux';
  return 'Quest-Log';
}

/// The stored sign-in. Server and username stay after signing out so the
/// next sign-in can start from them.
class ServerAccount {
  const ServerAccount({this.server, this.username, this.signedIn = false});

  final Uri? server;
  final String? username;
  final bool signedIn;
}

const _serverKey = 'server_url';
const _userKey = 'server_username';
const _refreshKey = 'server_refresh_token';

/// Talks to the Quest-Log server: sign-in, token refresh and JSON requests.
///
/// The refresh token lives in the [SecretStore]; the short-lived access
/// token only in memory. The server replaces the refresh token on every use
/// and ends the session if an old one shows up again, so refreshes never
/// run in parallel.
class ApiClient {
  ApiClient({
    required this.store,
    required this.transport,
    this.device = 'Quest-Log',
    DateTime Function()? now,
  }) : _now = now ?? DateTime.now;

  /// Where the sign-in is kept.
  final SecretStore store;

  /// How requests reach the server.
  final HttpTransport transport;
  final DateTime Function() _now;

  /// Sent at sign-in to name the session.
  final String device;

  /// Called after the server ended the session, e.g. after a password reset.
  void Function()? onSignedOut;

  Uri? _server;
  String? _access;
  DateTime? _accessExpires;
  Future<void>? _refreshing;

  Future<String?> _read(String key) async {
    try {
      return await store.read(key);
    } catch (_) {
      return null;
    }
  }

  /// The stored sign-in.
  Future<ServerAccount> account() async {
    final server = await _read(_serverKey);
    final username = await _read(_userKey);
    final refresh = await _read(_refreshKey);
    final uri = server == null ? null : Uri.tryParse(server);
    return ServerAccount(
      server: uri,
      username: username,
      signedIn: uri != null && username != null && refresh != null,
    );
  }

  /// Signs in and stores the session. Throws [ApiException], e.g. with
  /// `invalid_credentials` or `rate_limited`.
  Future<void> signIn(Uri server, String username, String password) async {
    final res = await transport.send(
      'POST',
      _url(server, '/api/v1/auth/login'),
      headers: _headers(null),
      body: jsonEncode({
        'username': username,
        'password': password,
        'device': device,
      }),
    );
    final tokens = _parseTokens(res);
    try {
      await store.write(_serverKey, server.toString());
      await store.write(_userKey, username);
      await store.write(_refreshKey, tokens.refresh);
    } catch (_) {
      throw const ApiException(ApiException.storage);
    }
    _server = server;
    _access = tokens.access;
    _accessExpires = tokens.expires;
  }

  /// Ends the session on the server (if it answers) and on this device.
  Future<void> signOut() async {
    // The caller knows the session ends; no separate notice.
    final notify = onSignedOut;
    onSignedOut = null;
    try {
      final server = await _currentServer();
      final token = await _validAccessToken();
      await transport.send(
        'POST',
        _url(server, '/api/v1/auth/logout'),
        headers: _headers(token),
      );
    } catch (_) {
      // Signing out on this device must work without the server.
    } finally {
      onSignedOut = notify;
    }
    await _forgetSession(notify: false);
  }

  /// Sends an authorized request and returns the decoded JSON answer.
  Future<Object?> request(
    String method,
    String path, {
    Map<String, String>? query,
    Map<String, Object?>? body,
  }) async {
    final server = await _currentServer();
    final url = _url(server, path, query);
    final payload = body == null ? null : jsonEncode(body);
    var token = await _validAccessToken();
    var res = await transport.send(
      method,
      url,
      headers: _headers(token),
      body: payload,
    );
    if (res.status == HttpStatus.unauthorized) {
      await _refresh(failedToken: token);
      token = _access ?? (throw const ApiException(ApiException.signedOut));
      res = await transport.send(
        method,
        url,
        headers: _headers(token),
        body: payload,
      );
      if (res.status == HttpStatus.unauthorized) {
        await _forgetSession();
        throw const ApiException(ApiException.signedOut, status: 401);
      }
    }
    return _decode(res);
  }

  Future<Uri> _currentServer() async {
    final known = _server;
    if (known != null) return known;
    final stored = await _read(_serverKey);
    final uri = stored == null ? null : Uri.tryParse(stored);
    if (uri == null) throw const ApiException(ApiException.signedOut);
    return _server = uri;
  }

  Future<String> _validAccessToken() async {
    final access = _access;
    final expires = _accessExpires;
    if (access != null &&
        expires != null &&
        _now().isBefore(expires.subtract(const Duration(seconds: 30)))) {
      return access;
    }
    await _refresh(failedToken: access);
    return _access ?? (throw const ApiException(ApiException.signedOut));
  }

  /// Gets a new token pair unless another call already did since
  /// [failedToken] was handed out. Concurrent callers share one refresh.
  Future<void> _refresh({required String? failedToken}) {
    final running = _refreshing;
    if (running != null) return running;
    if (_access != null && _access != failedToken) return Future.value();
    final next = _doRefresh().whenComplete(() {
      _refreshing = null;
    });
    _refreshing = next;
    return next;
  }

  Future<void> _doRefresh() async {
    final server = await _currentServer();
    final refresh = await _read(_refreshKey);
    if (refresh == null) {
      await _forgetSession();
      throw const ApiException(ApiException.signedOut);
    }
    final res = await transport.send(
      'POST',
      _url(server, '/api/v1/auth/refresh'),
      headers: _headers(null),
      body: jsonEncode({'refresh_token': refresh}),
    );
    if (res.status == HttpStatus.unauthorized) {
      await _forgetSession();
      throw const ApiException(ApiException.signedOut, status: 401);
    }
    final tokens = _parseTokens(res);
    try {
      await store.write(_refreshKey, tokens.refresh);
    } catch (_) {
      throw const ApiException(ApiException.storage);
    }
    _access = tokens.access;
    _accessExpires = tokens.expires;
  }

  Future<void> _forgetSession({bool notify = true}) async {
    _access = null;
    _accessExpires = null;
    try {
      await store.write(_refreshKey, null);
    } catch (_) {
      // Nothing more to do; the token is useless to the server now anyway.
    }
    if (notify) onSignedOut?.call();
  }

  static Map<String, String> _headers(String? token) => {
    'Accept': 'application/json',
    if (token != null) 'Authorization': 'Bearer $token',
  };

  static Uri _url(Uri server, String path, [Map<String, String>? query]) {
    final url = Uri.parse('$server$path');
    return query == null || query.isEmpty
        ? url
        : url.replace(queryParameters: query);
  }

  ({String access, String refresh, DateTime expires}) _parseTokens(
    HttpResult res,
  ) {
    final json = _decode(res);
    if (json is! Map) throw const ApiException(ApiException.badResponse);
    final access = json['access_token'];
    final refresh = json['refresh_token'];
    final expiresIn = json['expires_in'];
    if (access is! String ||
        refresh is! String ||
        expiresIn is! num ||
        access.isEmpty ||
        refresh.isEmpty) {
      throw const ApiException(ApiException.badResponse);
    }
    return (
      access: access,
      refresh: refresh,
      expires: _now().add(Duration(seconds: expiresIn.toInt())),
    );
  }

  static Object? _decode(HttpResult res) {
    Object? json;
    if (res.body.trim().isNotEmpty) {
      try {
        json = jsonDecode(res.body);
      } on FormatException {
        json = null;
      }
    }
    final ok = res.status >= 200 && res.status < 300;
    if (ok && (json != null || res.body.trim().isEmpty)) return json;
    if (!ok && json is Map && json['error'] is String) {
      final message = json['message'];
      throw ApiException(
        json['error'] as String,
        status: res.status,
        message: message is String ? message : null,
      );
    }
    throw ApiException(ApiException.badResponse, status: res.status);
  }
}

final httpTransportProvider = Provider<HttpTransport>((ref) {
  final transport = IoHttpTransport();
  ref.onDispose(transport.close);
  return transport;
});

final apiClientProvider = Provider<ApiClient>(
  (ref) => ApiClient(
    store: ref.watch(secretStoreProvider),
    transport: ref.watch(httpTransportProvider),
    device: deviceLabel(),
  ),
);
