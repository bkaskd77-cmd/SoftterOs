import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = { title: "SoftterOs · Synthetic intake demo", robots: { index: false, follow: false } };

export default function Layout({ children }: Readonly<{ children: React.ReactNode }>) {
  return <html lang="en"><body>{children}</body></html>;
}
