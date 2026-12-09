import { Link } from 'react-router'

export default function NotFoundPage() {
  return (
    <div className="py-10 text-zinc-400">
      <p className="text-zinc-200">There’s no page here.</p>
      <Link to="/" className="mt-2 inline-block text-violet-300 hover:text-violet-200">
        Go to the overview
      </Link>
    </div>
  )
}
