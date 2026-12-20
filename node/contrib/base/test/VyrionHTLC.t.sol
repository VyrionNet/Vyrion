// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

import {Test} from "forge-std/Test.sol";
import {VyrionHTLC} from "../src/VyrionHTLC.sol";
import {TestToken, Reenter} from "./TestToken.sol";

contract VyrionHTLCTest is Test {
    VyrionHTLC htlc;
    TestToken usdc;
    address alice = makeAddr("alice");
    address bob = makeAddr("bob");
    address eve = makeAddr("eve");

    function setUp() public {
        vm.warp(1_800_000_000);
        usdc = new TestToken();
        htlc = new VyrionHTLC(address(usdc));
        vm.deal(alice, 100 ether);
        usdc.mint(alice, 1_000_000e6);
    }

    function _hash(bytes32 s) internal pure returns (bytes32) {
        return sha256(abi.encodePacked(s));
    }

    // (hashes are computed before vm.prank / vm.expectRevert: sha256 is a
    // precompile call, which would otherwise take the cheatcode's turn)
    function _lockEth(uint256 amount, bytes32 secret, uint64 expiry) internal returns (bytes32 id) {
        bytes32 h = _hash(secret);
        vm.prank(alice);
        id = htlc.lock{value: amount}(bob, address(0), amount, h, expiry);
    }

    function _state(bytes32 id) internal view returns (VyrionHTLC.State st) {
        (,,,,,, st,) = htlc.locks(id);
    }

    // ---- fuzzed: any amount, secret and expiry within the rules ----

    function testFuzz_ClaimPaysReceiver(uint96 amount, bytes32 secret, uint32 life) public {
        amount = uint96(bound(amount, 1, 100 ether));
        life = uint32(bound(life, 1, 7 days));
        vm.assume(secret != bytes32(0));
        uint64 expiry = uint64(block.timestamp + life);
        bytes32 id = _lockEth(amount, secret, expiry);
        assertEq(id, htlc.lockId(alice, bob, address(0), amount, _hash(secret), expiry));
        vm.warp(expiry - 1);
        uint256 b0 = bob.balance;
        vm.prank(eve); // anyone may send the claim
        htlc.claim(id, secret);
        assertEq(bob.balance - b0, amount);
        assertEq(htlc.secrets(id), secret);
        assertEq(uint256(_state(id)), uint256(VyrionHTLC.State.Claimed));
        assertEq(address(htlc).balance, 0);
    }

    function testFuzz_WrongSecretNeverClaims(bytes32 secret, bytes32 guess) public {
        vm.assume(_hash(secret) != _hash(guess));
        bytes32 id = _lockEth(1 ether, secret, uint64(block.timestamp + 1 hours));
        vm.expectRevert(VyrionHTLC.WrongSecret.selector);
        htlc.claim(id, guess);
    }

    function testFuzz_RefundOnlyFromExpiry(uint32 life, uint32 at) public {
        life = uint32(bound(life, 1, 7 days));
        uint64 expiry = uint64(block.timestamp + life);
        bytes32 id = _lockEth(1 ether, bytes32(uint256(1)), expiry);
        at = uint32(bound(at, 0, 14 days));
        vm.warp(block.timestamp + at);
        if (block.timestamp < expiry) {
            vm.expectRevert(VyrionHTLC.NotExpired.selector);
            htlc.refund(id);
        } else {
            uint256 a0 = alice.balance;
            vm.prank(eve);
            htlc.refund(id);
            assertEq(alice.balance - a0, 1 ether);
        }
    }

    function testFuzz_ClaimOnlyBeforeExpiry(uint32 life, uint32 at) public {
        life = uint32(bound(life, 1, 7 days));
        uint64 expiry = uint64(block.timestamp + life);
        bytes32 s = bytes32(uint256(42));
        bytes32 id = _lockEth(1 ether, s, expiry);
        at = uint32(bound(at, 0, 14 days));
        vm.warp(block.timestamp + at);
        if (block.timestamp >= expiry) {
            vm.expectRevert(VyrionHTLC.Expired.selector);
        }
        htlc.claim(id, s);
    }

    // ---- terms ----

    function test_RefusesBadTerms() public {
        bytes32 h = _hash(bytes32(uint256(1)));
        uint64 e = uint64(block.timestamp + 1 hours);
        vm.startPrank(alice);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(address(0), address(0), 1, h, e);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(alice, address(0), 1, h, e);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 0}(bob, address(0), 0, h, e);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(bob, address(0), 1, bytes32(0), e);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(bob, address(0), 1, h, uint64(block.timestamp));
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(bob, address(0), 1, h, uint64(block.timestamp + 7 days + 1));
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 2}(bob, address(0), 1, h, e);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 0}(bob, address(0xdead), 1, h, e);
        usdc.approve(address(htlc), 10);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock{value: 1}(bob, address(usdc), 10, h, e);
        htlc.lock{value: 1}(bob, address(0), 1, h, e);
        vm.expectRevert(VyrionHTLC.Exists.selector);
        htlc.lock{value: 1}(bob, address(0), 1, h, e);
        vm.stopPrank();
    }

    function test_USDCClaimAndRefund() public {
        bytes32 s = bytes32(uint256(7));
        uint64 e = uint64(block.timestamp + 1 hours);
        bytes32 h1 = _hash(s);
        bytes32 h2 = _hash(bytes32(uint256(8)));
        vm.startPrank(alice);
        usdc.approve(address(htlc), 300e6);
        bytes32 id1 = htlc.lock(bob, address(usdc), 100e6, h1, e);
        bytes32 id2 = htlc.lock(bob, address(usdc), 200e6, h2, e);
        vm.stopPrank();
        assertEq(usdc.balanceOf(address(htlc)), 300e6);
        htlc.claim(id1, s);
        assertEq(usdc.balanceOf(bob), 100e6);
        vm.warp(e);
        htlc.refund(id2);
        assertEq(usdc.balanceOf(alice), 1_000_000e6 - 100e6);
        assertEq(usdc.balanceOf(address(htlc)), 0);
    }

    function test_FeeOnTransferRefused() public {
        usdc.setFee(100);
        bytes32 h = _hash(bytes32(uint256(1)));
        vm.startPrank(alice);
        usdc.approve(address(htlc), 100e6);
        vm.expectRevert(VyrionHTLC.BadTerms.selector);
        htlc.lock(bob, address(usdc), 100e6, h, uint64(block.timestamp + 1 hours));
        vm.stopPrank();
    }

    function test_FrozenReceiverThenRefund() public {
        bytes32 s = bytes32(uint256(3));
        uint64 e = uint64(block.timestamp + 1 hours);
        bytes32 h = _hash(s);
        vm.startPrank(alice);
        usdc.approve(address(htlc), 10e6);
        bytes32 id = htlc.lock(bob, address(usdc), 10e6, h, e);
        vm.stopPrank();
        usdc.setFrozen(bob, true);
        vm.expectRevert(VyrionHTLC.TransferFailed.selector);
        htlc.claim(id, s);
        assertEq(htlc.secrets(id), bytes32(0));
        vm.warp(e);
        htlc.refund(id);
        assertEq(usdc.balanceOf(alice), 1_000_000e6);
    }

    function test_ReentrantRefundFails() public {
        Reenter r = new Reenter(address(htlc));
        vm.deal(address(this), 2 ether);
        uint64 e = uint64(block.timestamp + 1 hours);
        bytes32 h = _hash(bytes32(uint256(5)));
        r.lockFor{value: 1 ether}(bob, h, e);
        _lockEth(1 ether, bytes32(uint256(5)), e); // someone else's lock with the same hash
        vm.warp(e);
        bytes32 id = r.id();
        vm.expectRevert(VyrionHTLC.TransferFailed.selector);
        htlc.refund(id);
        assertEq(address(htlc).balance, 2 ether);
    }

    function test_ReentrantClaimFails() public {
        Reenter r = new Reenter(address(htlc));
        bytes32 s = bytes32(uint256(6));
        uint64 e = uint64(block.timestamp + 1 hours);
        bytes32 h = _hash(s);
        vm.prank(alice);
        bytes32 id = htlc.lock{value: 1 ether}(address(r), address(0), 1 ether, h, e);
        _lockEth(1 ether, bytes32(uint256(9)), e);
        r.setTarget(id, s);
        vm.expectRevert(VyrionHTLC.TransferFailed.selector);
        htlc.claim(id, s);
        assertEq(address(htlc).balance, 2 ether);
    }
}

/// Invariant: the contract always holds exactly what its open locks owe.
contract Handler is Test {
    VyrionHTLC public htlc;
    TestToken public usdc;
    bytes32[] public ids;
    mapping(bytes32 => bytes32) public secretOf;
    uint256 public openEth;
    uint256 public openUsdc;
    address[3] users = [address(0xA11CE), address(0xB0B), address(0xE5E)];

    constructor(VyrionHTLC h, TestToken u) {
        htlc = h;
        usdc = u;
        for (uint256 i = 0; i < 3; i++) {
            vm.deal(users[i], 1_000 ether);
            usdc.mint(users[i], 1e15);
            vm.prank(users[i]);
            usdc.approve(address(h), type(uint256).max);
        }
    }

    function lock(uint256 from, uint256 to, bool token, uint96 amount, bytes32 secret, uint32 life) external {
        address a = users[from % 3];
        address b = users[to % 3];
        if (a == b || secret == bytes32(0)) return;
        amount = uint96(bound(amount, 1, 10 ether));
        uint64 expiry = uint64(block.timestamp + bound(life, 1, 7 days));
        bytes32 h = sha256(abi.encodePacked(secret));
        vm.prank(a);
        bytes32 id;
        if (token) {
            id = htlc.lock(b, address(usdc), amount, h, expiry);
            openUsdc += amount;
        } else {
            id = htlc.lock{value: amount}(b, address(0), amount, h, expiry);
            openEth += amount;
        }
        ids.push(id);
        secretOf[id] = secret;
    }

    function claim(uint256 i) external {
        if (ids.length == 0) return;
        bytes32 id = ids[i % ids.length];
        (,, address token, uint256 amount,, uint64 expiry, VyrionHTLC.State st,) = htlc.locks(id);
        if (st != VyrionHTLC.State.Locked || block.timestamp >= expiry) return;
        htlc.claim(id, secretOf[id]);
        if (token == address(0)) openEth -= amount;
        else openUsdc -= amount;
    }

    function refund(uint256 i) external {
        if (ids.length == 0) return;
        bytes32 id = ids[i % ids.length];
        (,, address token, uint256 amount,, uint64 expiry, VyrionHTLC.State st,) = htlc.locks(id);
        if (st != VyrionHTLC.State.Locked || block.timestamp < expiry) return;
        htlc.refund(id);
        if (token == address(0)) openEth -= amount;
        else openUsdc -= amount;
    }

    function wait(uint32 secs) external {
        vm.warp(block.timestamp + bound(secs, 1, 2 days));
    }
}

contract VyrionHTLCInvariants is Test {
    VyrionHTLC htlc;
    TestToken usdc;
    Handler handler;

    function setUp() public {
        vm.warp(1_800_000_000);
        usdc = new TestToken();
        htlc = new VyrionHTLC(address(usdc));
        handler = new Handler(htlc, usdc);
        targetContract(address(handler));
    }

    function invariant_HoldsExactlyWhatIsOwed() public view {
        assertEq(address(htlc).balance, handler.openEth());
        assertEq(usdc.balanceOf(address(htlc)), handler.openUsdc());
    }
}
