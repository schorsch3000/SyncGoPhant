<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper;

/**
 * Shared parts of the encrypted envelope: "SGP1" | u8 len | key id | salt[16],
 * then frames of u32 length (bit 31 = final) + AES-256-GCM ciphertext + tag.
 * Keys are HKDF-SHA256(secret, salt, info), the nonce is the frame index and
 * the AAD binds the preamble, the index and the final flag.
 */
final class Envelope
{
    /**
     * @param resource $fh
     */
    public static function readExact($fh, int $n): string
    {
        $out = '';
        while (strlen($out) < $n) {
            $chunk = fread($fh, max(1, $n - strlen($out)));
            if ($chunk === false || $chunk === '') {
                throw new HelperError('truncated', 'unexpected end of input');
            }
            $out .= $chunk;
        }

        return $out;
    }

    public static function nonce(int $idx): string
    {
        return "\0\0\0\0" . pack('J', $idx);
    }

    public static function aad(string $pre, int $idx, bool $final): string
    {
        return $pre . pack('J', $idx) . ($final ? "\1" : "\0");
    }

    public static function key(string $secret, string $salt, string $info): string
    {
        return hash_hkdf('sha256', $secret, 32, $info, $salt);
    }
}
