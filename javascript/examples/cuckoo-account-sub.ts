import { address, getAddressDecoder } from '@solana/kit';
import {
  subscribe,
  CommitmentLevel,
  CompressedAccountFilterSet,
  SubscribeUpdate,
  LaserstreamConfig,
} from '../client';

async function main() {
  const config: LaserstreamConfig = {
    apiKey: 'your-api-key',
    endpoint: 'your-endpoint',
  };

  // The accounts you want to track.
  const addresses = [
    address('EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v'), // USDC
    address('So11111111111111111111111111111111111111112'),  // wSOL
  ];

  // Build a compact cuckoo filter instead of sending the full pubkey list.
  // Size capacity for your peak tracked-set size.
  const tracked = new CompressedAccountFilterSet(1_000_000);
  for (const key of addresses) {
    tracked.insert(key);
  }

  // Attach the filter to the request (no explicit account list needed).
  const request: any = { accounts: {}, commitment: CommitmentLevel.PROCESSED };
  tracked.insertIntoSubscribeRequest(request, 'tracked-accounts');

  const decoder = getAddressDecoder();
  const stream = await subscribe(
    config,
    request,
    async (update: SubscribeUpdate) => {
      // Filter out false positives using the raw key before decoding for display.
      const key = update.account?.account?.pubkey;
      if (!key || !tracked.contains(key)) return;
      console.log('account update:', decoder.decode(key), update.account);
    },
    (error: Error) => {
      console.error('Stream error:', error);
    }
  );

  process.on('SIGINT', () => {
    stream.cancel();
    process.exit(0);
  });
}

main().catch(console.error);
