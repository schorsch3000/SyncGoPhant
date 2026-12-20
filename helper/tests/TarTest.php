<?php

declare(strict_types=1);

namespace SyncGoPhant\Helper\Tests;

use PHPUnit\Framework\TestCase;
use SyncGoPhant\Helper\Input;
use SyncGoPhant\Helper\Tar;

final class TarTest extends TestCase
{
    private static function entry(string $name, string $data): string
    {
        return Tar::header($name, strlen($data), 0644, 1700000000) . $data . Tar::pad(strlen($data));
    }

    public function testReadsWhatItWrites(): void
    {
        $long = str_repeat('dir/', 40) . 'file.txt';
        $stream = self::entry('a.txt', 'hello') . self::entry($long, str_repeat('x', 1000)) . str_repeat("\0", 1024);
        $in = new Input(new StringSource($stream, 100), false);

        $e = Tar::next($in);
        self::assertNotNull($e);
        self::assertSame('a.txt', $e['name']);
        self::assertSame(5, $e['size']);
        self::assertSame(0644, $e['mode']);
        self::assertSame('hello', $in->readExact(5));
        $in->readExact(strlen(Tar::pad(5)));

        $e = Tar::next($in);
        self::assertNotNull($e);
        self::assertSame($long, $e['name'], 'long names use a PAX path record');
        Tar::skip($in, $e['size']);

        self::assertNull(Tar::next($in));
    }

    public function testSymlinkAndPaxRecords(): void
    {
        $pax = Tar::paxRecord('SGP.expect', '-') . Tar::paxRecord('linkpath', 'releases/v2');
        $stream = Tar::block('PaxHeader', strlen($pax), 0644, 0, 'x') . $pax . Tar::pad(strlen($pax))
            . Tar::block('current', 0, 0777, 0, '2', 'ignored-short-name')
            . str_repeat("\0", 1024);
        $e = Tar::next(new Input(new StringSource($stream), false));
        self::assertNotNull($e);
        self::assertSame('2', $e['type']);
        self::assertSame('releases/v2', $e['link'], 'linkpath overrides the header field');
        self::assertSame('-', $e['pax']['SGP.expect']);
    }

    public function testPaxRecordLengthIsSelfConsistent(): void
    {
        foreach ([1, 5, 90, 95, 996] as $n) {
            $rec = Tar::paxRecord('k', str_repeat('v', $n));
            self::assertSame(strlen($rec), (int) $rec, "record for value length $n");
        }
    }
}
