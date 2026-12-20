<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use PHPUnit\Framework\TestCase;
use SyncGoPhant\Helper\HelperError;
use SyncGoPhant\Helper\Opener;
use SyncGoPhant\Helper\Sealer;
use SyncGoPhant\Helper\Sgp;

final class EnvelopeTest extends TestCase
{
    private const SECRET = '0123456789abcdef0123456789abcdef';

    private const SALT = 'saltsaltsaltsalt';

    private const PRE = "SGP1\x02k1saltsaltsaltsalt";

    /**
     * @return resource
     */
    private static function seal(string $body, bool $gzip = false)
    {
        $mem = fopen('php://memory', 'w+b');
        self::assertIsResource($mem);
        $s = new Sealer($mem, self::SECRET, self::SALT, self::PRE, 'sgp resp');
        $s->header(['ok' => true]);
        if ($gzip) {
            $s->gzip(2);
        }
        $s->write($body);
        $s->close();
        rewind($mem);
        self::assertSame(self::PRE, fread($mem, strlen(self::PRE)));

        return $mem;
    }

    public function testRoundTripAcrossFrames(): void
    {
        $body = random_bytes(Sgp::MAX_FRAME * 2 + 123);
        $o = new Opener(self::seal($body), self::SECRET, self::SALT, self::PRE, 'sgp resp');
        [$hdr, $final] = $o->frame();
        self::assertFalse($final);
        self::assertSame(['ok' => true], json_decode($hdr, true));
        $got = '';
        while (($c = $o->read(65536)) !== '') {
            $got .= $c;
        }
        self::assertSame($body, $got);
        self::assertTrue($o->done);
    }

    public function testGzipBody(): void
    {
        $body = str_repeat('compressible ', 10000);
        $o = new Opener(self::seal($body, true), self::SECRET, self::SALT, self::PRE, 'sgp resp');
        $o->frame();
        $raw = '';
        while (($c = $o->read(65536)) !== '') {
            $raw .= $c;
        }
        self::assertLessThan(strlen($body), strlen($raw));
        self::assertSame($body, gzdecode($raw));
    }

    public function testWrongKeyFails(): void
    {
        $o = new Opener(self::seal('x'), self::SECRET, self::SALT, self::PRE, 'sgp req');
        $this->expectException(HelperError::class);
        $this->expectExceptionMessage('authentication');
        $o->frame();
    }

    public function testTamperedFrameFails(): void
    {
        $mem = self::seal('hello');
        $all = (string) stream_get_contents($mem);
        $all[10] = chr(ord($all[10]) ^ 1);
        $t = fopen('php://memory', 'w+b');
        self::assertIsResource($t);
        fwrite($t, $all);
        rewind($t);
        $o = new Opener($t, self::SECRET, self::SALT, self::PRE, 'sgp resp');
        $this->expectException(HelperError::class);
        $o->frame();
    }

    public function testTruncatedStreamFails(): void
    {
        $mem = self::seal('hello');
        $all = (string) stream_get_contents($mem);
        $t = fopen('php://memory', 'w+b');
        self::assertIsResource($t);
        fwrite($t, substr($all, 0, -5));
        rewind($t);
        $o = new Opener($t, self::SECRET, self::SALT, self::PRE, 'sgp resp');
        $o->frame();
        $this->expectException(HelperError::class);
        $this->expectExceptionMessage('unexpected end');
        $o->read(10);
    }
}
