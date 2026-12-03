import 'dart:io' show Platform;

import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';

/// Small key-value store for the server address and sign-in tokens. Values
/// live in the platform's secure storage (Keystore, Keychain, libsecret,
/// Windows Credential Manager), never in the app database or in backups.
abstract class SecretStore {
  Future<String?> read(String key);

  /// Stores [value]; null removes the key.
  Future<void> write(String key, String? value);
}

class SecureSecretStore implements SecretStore {
  SecureSecretStore()
    : _storage = Platform.isMacOS
          // The data protection keychain needs a provisioning profile. The
          // classic keychain keeps items per app as well and needs none.
          ? const FlutterSecureStorage(
              mOptions: MacOsOptions(usesDataProtectionKeychain: false),
            )
          : const FlutterSecureStorage();

  final FlutterSecureStorage _storage;

  @override
  Future<String?> read(String key) => _storage.read(key: key);

  @override
  Future<void> write(String key, String? value) =>
      _storage.write(key: key, value: value);
}

final secretStoreProvider = Provider<SecretStore>((_) => SecureSecretStore());
